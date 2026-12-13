//! mTLS HTTP client to hula.
//!
//! Built once per agent process from the PEM blobs in the loaded
//! agent yaml. Each verb dispatcher calls a typed method on the
//! client and gets back a parsed response or a structured
//! ClientError that the HLAP layer maps to an err envelope.
//!
//! Server verification uses explicitly configured roots. The managed
//! profile requires a serving CA supplied with `--extra-ca`.
//! SNI and hostname verification follow
//! `cfg.agent.hula_host`; the URL we build always uses that host,
//! and `--resolve` overrides DNS lookups at the socket layer
//! without touching SNI.

use std::net::SocketAddr;
use std::path::PathBuf;

use serde::Deserialize;

use crate::config::AgentConfig;

/// Serving CA files and optional DNS overrides for the Hula connection.
#[derive(Default, Debug)]
pub struct ClientOverrides {
    /// DNS overrides — domain → IP:port. Forwarded to reqwest's
    /// `resolve_to_addrs` which intercepts at the socket layer; SNI
    /// continues to use the URL's hostname so server certs validate
    /// against the canonical name.
    pub resolves: Vec<(String, SocketAddr)>,
    /// PEM trust bundles for the serving certificates.
    /// Required for the managed TLS profile.
    pub extra_ca_paths: Vec<PathBuf>,
}

/// Errors from the HTTP client. The HLAP layer maps these onto wire
/// err strings + HlapCode values; everything below is hidden from
/// the HLAP client.
#[derive(Debug)]
pub enum ClientError {
    /// reqwest::Client::build or Identity parsing failed at startup.
    /// Surfaces as a process-exit error from main, not a per-verb
    /// envelope — we only build the client once and refuse to run if
    /// it can't be constructed.
    Build(String),
    /// Network-layer failure (DNS, TCP, TLS handshake) reaching hula.
    Network(String),
    /// Hula returned a non-2xx status; status + body for caller to
    /// surface via the err envelope.
    Http { status: u16, body: String },
    /// Body parsed but didn't match the expected JSON shape for the
    /// verb's response.
    Decode(String),
}

impl std::fmt::Display for ClientError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            ClientError::Build(s) => write!(f, "build client: {}", s),
            ClientError::Network(s) => write!(f, "network: {}", s),
            ClientError::Http { status, body } => {
                let snippet: String = body.chars().take(200).collect();
                write!(f, "hula returned HTTP {}: {}", status, snippet)
            }
            ClientError::Decode(s) => write!(f, "decode response: {}", s),
        }
    }
}

impl std::error::Error for ClientError {}

/// Walk a reqwest::Error's source chain and join the messages. The
/// default Display impl only renders the top-level "error sending
/// request for url (...)" which hides what actually went wrong
/// (TLS handshake failed? DNS not found? connection refused?).
fn fmt_reqwest_err(e: &reqwest::Error) -> String {
    let mut out = e.to_string();
    let mut cur: &dyn std::error::Error = e;
    while let Some(src) = cur.source() {
        out.push_str(": ");
        out.push_str(&src.to_string());
        cur = src;
    }
    out
}

/// Response shape for `POST /api/agent/build`. Mirrors the Go
/// handler's triggerBuildResponse — keep in sync. Only `build_id`
/// is consumed by the verb dispatcher today; `status` here is the
/// trigger-time status ("build_triggered") and we rely on the
/// log-stream's terminal envelope for the actual final status.
/// Kept on the struct for forward-compat and so the field gets
/// validated as present in the JSON.
#[derive(Debug, Deserialize)]
pub struct TriggerBuildResponse {
    pub build_id: String,
    #[allow(dead_code)]
    pub status: String,
}

/// Long-lived mTLS HTTP client. Constructed once at startup; cloned
/// cheaply via Arc by the HLAP connection handlers.
pub struct HulaClient {
    inner: reqwest::Client,
    base_url: String,
}

impl HulaClient {
    pub fn new(cfg: &AgentConfig, overrides: &ClientOverrides) -> Result<Self, ClientError> {
        // reqwest::Identity::from_pem wants the cert + key concatenated
        // in one PEM bundle. The agent yaml stores them as separate
        // strings; we splice them here. Newline between is mandatory
        // when the cert doesn't already end with one (yaml block
        // scalars sometimes drop trailing newlines).
        let mut bundle = String::with_capacity(cfg.agent.mtls.cert.len() + cfg.agent.mtls.key.len() + 1);
        bundle.push_str(&cfg.agent.mtls.cert);
        if !cfg.agent.mtls.cert.ends_with('\n') {
            bundle.push('\n');
        }
        bundle.push_str(&cfg.agent.mtls.key);

        let mut builder = reqwest::Client::builder()
            // Don't follow redirects — internal endpoints shouldn't
            // ever 30x, and a 30x would mask permission/routing bugs.
            .redirect(reqwest::redirect::Policy::none())
            // Hula's build-trigger handler returns quickly (it's
            // async on the server side); short timeout catches a
            // wedged listener early without affecting normal flow.
            .timeout(std::time::Duration::from_secs(30));

        let mut roots = Vec::with_capacity(1 + overrides.extra_ca_paths.len());
        if !cfg.agent.mtls.ca.trim().is_empty() {
            let ca = reqwest::Certificate::from_pem(cfg.agent.mtls.ca.as_bytes())
                .map_err(|e| ClientError::Build(format!("ca: {}", e)))?;
            roots.push(ca);
        }

        // Operator-supplied additional trust roots. Read once at
        // construction; we don't re-read on signal because
        // hula-agent is short-lived and the operator can restart it
        // when the trust store changes.
        let mut managed_roots = Vec::new();
        for path in &overrides.extra_ca_paths {
            let pem = std::fs::read(path)
                .map_err(|e| ClientError::Build(format!("read {}: {}", path.display(), e)))?;
            if cfg.post_quantum_tls {
                managed_roots.push(pem);
                continue;
            }
            let ca = reqwest::Certificate::from_pem(&pem)
                .map_err(|e| ClientError::Build(format!("parse {}: {}", path.display(), e)))?;
            roots.push(ca);
        }

        builder = if cfg.post_quantum_tls {
            let tls = crate::managed_tls::client_config(bundle.as_bytes(), &managed_roots)
                .map_err(|error| ClientError::Build(error.to_string()))?;
            builder.tls_backend_preconfigured(tls)
        } else {
            let identity = reqwest::Identity::from_pem(bundle.as_bytes())
                .map_err(|e| ClientError::Build(format!("identity: {}", e)))?;
            builder
                .tls_backend_rustls()
                .identity(identity)
                .tls_certs_only(roots)
        };

        // DNS overrides. Applied per-domain; SNI and Host header
        // continue to use the URL's hostname so the cert SAN check
        // still passes.
        for (domain, addr) in &overrides.resolves {
            builder = builder.resolve(domain, *addr);
        }

        let inner = builder
            .build()
            .map_err(|e| ClientError::Build(format!("client: {}", e)))?;

        let base_url = format!("https://{}", cfg.agent.hula_host);

        Ok(Self { inner, base_url })
    }

    /// POST /api/agent/build — synchronous trigger; hula returns the
    /// new build_id immediately and the build runs in the background.
    /// `open_build_stream` consumes the build's log output once a
    /// build_id is in hand.
    pub async fn trigger_build(&self, site: &str) -> Result<TriggerBuildResponse, ClientError> {
        let url = format!("{}/api/agent/build", self.base_url);
        let resp = self
            .inner
            .post(&url)
            .json(&serde_json::json!({ "site": site }))
            .send()
            .await
            .map_err(|e| ClientError::Network(fmt_reqwest_err(&e)))?;

        let status = resp.status();
        let bytes = resp
            .bytes()
            .await
            .map_err(|e| ClientError::Network(format!("read body: {}", e)))?;

        if !status.is_success() {
            let body = String::from_utf8_lossy(&bytes).into_owned();
            return Err(ClientError::Http {
                status: status.as_u16(),
                body,
            });
        }

        serde_json::from_slice::<TriggerBuildResponse>(&bytes)
            .map_err(|e| ClientError::Decode(format!("{}; body was: {}", e, String::from_utf8_lossy(&bytes))))
    }

    /// GET /api/agent/build/{build_id}/stream — opens an NDJSON
    /// streaming response. The caller drives the body stream via
    /// `Response::bytes_stream()` and parses one `\n`-delimited JSON
    /// object per envelope. Override timeout to None so a long-
    /// running build doesn't trip the per-request 30s budget the
    /// client was constructed with.
    pub async fn open_build_stream(&self, build_id: &str) -> Result<reqwest::Response, ClientError> {
        let url = format!("{}/api/agent/build/{}/stream", self.base_url, build_id);
        let resp = self
            .inner
            .get(&url)
            // Streaming response can outlast the client's default
            // 30s timeout. Per-request override.
            .timeout(std::time::Duration::from_secs(3600))
            .send()
            .await
            .map_err(|e| ClientError::Network(fmt_reqwest_err(&e)))?;

        if !resp.status().is_success() {
            let status = resp.status().as_u16();
            let body = resp.text().await.unwrap_or_default();
            return Err(ClientError::Http { status, body });
        }
        Ok(resp)
    }
}
