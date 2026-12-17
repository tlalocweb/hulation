use std::sync::Arc;

use rustls::client::danger::{HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier};
use rustls::client::{Resumption, WebPkiServerVerifier};
use rustls::crypto::WebPkiSupportedAlgorithms;
use rustls::pki_types::pem::PemObject;
use rustls::pki_types::{CertificateDer, PrivateKeyDer, ServerName, UnixTime};
use rustls::{
    CertificateError, CipherSuite, ClientConfig, DigitallySignedStruct, Error, NamedGroup,
    RootCertStore, SignatureScheme,
};
use x509_parser::certificate::X509Certificate;

pub fn client_config(identity: &[u8], server_roots: &[Vec<u8>]) -> Result<ClientConfig, Error> {
    let mut provider = rustls::crypto::aws_lc_rs::default_provider();
    provider
        .kx_groups
        .retain(|group| group.name() == NamedGroup::X25519MLKEM768);
    provider
        .cipher_suites
        .retain(|suite| suite.suite() == CipherSuite::TLS13_AES_256_GCM_SHA384);
    let schemes = provider.signature_verification_algorithms.mapping;
    let index = schemes
        .iter()
        .position(|(scheme, _)| *scheme == SignatureScheme::ML_DSA_87)
        .ok_or_else(|| Error::General("managed TLS requires ML-DSA-87".into()))?;
    provider.signature_verification_algorithms = WebPkiSupportedAlgorithms {
        all: schemes[index].1,
        mapping: &schemes[index..=index],
    };
    let provider = Arc::new(provider);

    let mut roots = RootCertStore::empty();
    for pem in server_roots {
        for der in certificates(pem)? {
            let cert = check_certificate(&der)?;
            if !cert.is_ca()
                || !cert
                    .key_usage()
                    .is_ok_and(|usage| usage.is_none_or(|usage| usage.value.key_cert_sign()))
            {
                return Err(Error::General("expected an ML-DSA-87 server CA".into()));
            }
            roots.add(der)?;
        }
    }
    if roots.is_empty() {
        return Err(Error::General(
            "managed TLS requires the server CA via --extra-ca".into(),
        ));
    }
    let verifier = WebPkiServerVerifier::builder_with_provider(Arc::new(roots), provider.clone())
        .build()
        .map_err(|error| Error::General(error.to_string()))?;

    let chain = certificates(identity)?;
    for der in &chain {
        check_certificate(der)?;
    }
    let key = PrivateKeyDer::from_pem_slice(identity)
        .map_err(|error| Error::General(format!("load managed TLS private key: {error}")))?;
    let mut config = ClientConfig::builder_with_provider(provider)
        .with_protocol_versions(&[&rustls::version::TLS13])?
        .dangerous()
        .with_custom_certificate_verifier(Arc::new(ManagedServerVerifier(verifier)))
        .with_client_auth_cert(chain, key)?;
    config.resumption = Resumption::disabled();
    config.alpn_protocols = vec![b"http/1.1".to_vec()];
    Ok(config)
}

fn certificates(pem: &[u8]) -> Result<Vec<CertificateDer<'static>>, Error> {
    let certs = CertificateDer::pem_slice_iter(pem)
        .collect::<Result<Vec<_>, _>>()
        .map_err(|error| Error::General(format!("load managed TLS certificates: {error}")))?;
    if certs.is_empty() {
        return Err(Error::General("expected PEM certificates".into()));
    }
    Ok(certs)
}

fn check_certificate<'a>(der: &'a CertificateDer<'_>) -> Result<X509Certificate<'a>, Error> {
    let invalid = || Error::InvalidCertificate(CertificateError::ApplicationVerificationFailure);
    let (tail, cert) = x509_parser::parse_x509_certificate(der.as_ref()).map_err(|_| invalid())?;
    let key = cert.public_key();
    let algorithm = &key.algorithm;
    if !tail.is_empty()
        || algorithm.algorithm.to_id_string() != "2.16.840.1.101.3.4.3.19"
        || algorithm.parameters.is_some()
        || key.subject_public_key.unused_bits != 0
        || key.subject_public_key.data.len() != 2592
        || cert.signature_algorithm != *algorithm
        || cert.signature != *algorithm
    {
        return Err(invalid());
    }
    Ok(cert)
}

#[derive(Debug)]
struct ManagedServerVerifier(Arc<WebPkiServerVerifier>);

impl ServerCertVerifier for ManagedServerVerifier {
    fn verify_server_cert(
        &self,
        leaf: &CertificateDer<'_>,
        intermediates: &[CertificateDer<'_>],
        name: &ServerName<'_>,
        ocsp: &[u8],
        now: UnixTime,
    ) -> Result<ServerCertVerified, Error> {
        for certificate in std::iter::once(leaf).chain(intermediates) {
            check_certificate(certificate)?;
        }
        self.0
            .verify_server_cert(leaf, intermediates, name, ocsp, now)
    }

    fn verify_tls12_signature(
        &self,
        message: &[u8],
        certificate: &CertificateDer<'_>,
        signature: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, Error> {
        self.0
            .verify_tls12_signature(message, certificate, signature)
    }

    fn verify_tls13_signature(
        &self,
        message: &[u8],
        certificate: &CertificateDer<'_>,
        signature: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, Error> {
        self.0
            .verify_tls13_signature(message, certificate, signature)
    }

    fn supported_verify_schemes(&self) -> Vec<SignatureScheme> {
        self.0.supported_verify_schemes()
    }
}

#[cfg(test)]
mod tests;
