use super::*;
use rcgen::{BasicConstraints, CertificateParams, ExtendedKeyUsagePurpose, IsCa, Issuer, KeyPair};
use rustls::pki_types::PrivatePkcs8KeyDer;
use rustls::server::WebPkiClientVerifier;
use rustls::{HandshakeKind, ProtocolVersion, ServerConfig};
use std::time::Duration;
use tokio::io::{AsyncBufReadExt, AsyncWriteExt, BufReader};
use tokio::net::TcpListener;
use tokio_rustls::TlsAcceptor;

fn issuer() -> (Issuer<'static, KeyPair>, rcgen::Certificate) {
    let key = KeyPair::generate_for(&rcgen::PKCS_ML_DSA_87).unwrap();
    let mut parameters = CertificateParams::default();
    parameters.is_ca = IsCa::Ca(BasicConstraints::Unconstrained);
    let root = parameters.self_signed(&key).unwrap();
    (Issuer::new(parameters, key), root)
}

#[tokio::test]
async fn managed_http_authenticates_with_the_supported_alpn_and_full_handshakes() {
    let name = "hula.test";
    let (server_issuer, server_root) = issuer();
    let (client_issuer, client_root) = issuer();

    let server_key = KeyPair::generate_for(&rcgen::PKCS_ML_DSA_87).unwrap();
    let mut parameters = CertificateParams::new(vec![name.into()]).unwrap();
    parameters.extended_key_usages = vec![ExtendedKeyUsagePurpose::ServerAuth];
    let server_leaf = parameters.signed_by(&server_key, &server_issuer).unwrap();

    let client_key = KeyPair::generate_for(&rcgen::PKCS_ML_DSA_87).unwrap();
    let mut parameters = CertificateParams::default();
    parameters.extended_key_usages = vec![ExtendedKeyUsagePurpose::ClientAuth];
    let client_leaf = parameters.signed_by(&client_key, &client_issuer).unwrap();
    let identity = client_leaf.pem() + &client_key.serialize_pem();

    let mut client_roots = RootCertStore::empty();
    client_roots.add(client_root.der().clone()).unwrap();
    let provider = Arc::new(rustls::crypto::aws_lc_rs::default_provider());
    let verifier =
        WebPkiClientVerifier::builder_with_provider(Arc::new(client_roots), provider.clone())
            .build()
            .unwrap();
    let mut server_tls = ServerConfig::builder_with_provider(provider)
        .with_protocol_versions(&[&rustls::version::TLS13])
        .unwrap()
        .with_client_cert_verifier(verifier)
        .with_single_cert(
            vec![server_leaf.der().clone()],
            PrivatePkcs8KeyDer::from(server_key.serialize_der()).into(),
        )
        .unwrap();
    server_tls.alpn_protocols = vec![b"h2".to_vec(), b"http/1.1".to_vec()];

    let listener = TcpListener::bind(("127.0.0.1", 0)).await.unwrap();
    let address = listener.local_addr().unwrap();
    let acceptor = TlsAcceptor::from(Arc::new(server_tls));
    let serve = async {
        for _ in 0..2 {
            let (stream, _) = listener.accept().await.unwrap();
            let stream = acceptor.accept(stream).await.unwrap();
            let (_, tls) = stream.get_ref();
            assert_eq!(tls.alpn_protocol(), Some(b"http/1.1".as_slice()));
            assert_eq!(tls.protocol_version(), Some(ProtocolVersion::TLSv1_3));
            assert_eq!(
                tls.negotiated_key_exchange_group().unwrap().name(),
                NamedGroup::X25519MLKEM768,
            );
            assert_eq!(
                tls.negotiated_cipher_suite().unwrap().suite(),
                CipherSuite::TLS13_AES_256_GCM_SHA384,
            );
            assert_eq!(tls.handshake_kind(), Some(HandshakeKind::Full));
            assert_eq!(
                tls.peer_certificates().unwrap(),
                &[client_leaf.der().clone()]
            );
            let mut stream = BufReader::new(stream);
            let mut line = String::new();
            stream.read_line(&mut line).await.unwrap();
            assert_eq!(line, "GET /ready HTTP/1.1\r\n");
            loop {
                line.clear();
                let length = stream.read_line(&mut line).await.unwrap();
                assert_ne!(length, 0);
                if line == "\r\n" {
                    break;
                }
            }
            stream
                .get_mut()
                .write_all(b"HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nOK")
                .await
                .unwrap();
            stream.get_mut().shutdown().await.unwrap();
        }
    };
    let client_tls = client_config(identity.as_bytes(), &[server_root.pem().into_bytes()]).unwrap();
    let client = reqwest::Client::builder()
        .tls_backend_preconfigured(client_tls)
        .no_proxy()
        .resolve(name, address)
        .build()
        .unwrap();
    let request = async {
        let url = format!("https://{name}:{}/ready", address.port());
        for _ in 0..2 {
            let reply = client.get(&url).send().await.unwrap();
            assert_eq!(reply.status(), reqwest::StatusCode::OK);
            assert_eq!(reply.text().await.unwrap(), "OK");
        }
    };

    tokio::time::timeout(Duration::from_secs(10), async {
        tokio::join!(serve, request)
    })
    .await
    .expect("completed authenticated HTTP over two independent TLS connections");
}
