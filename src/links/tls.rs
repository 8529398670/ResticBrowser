//! The certificate of the link port. Nobody vouches for it: the other server
//! knows it by its hash, which came with the code.

use std::sync::Arc;

use anyhow::Context;
use rustls::client::danger::{ HandshakeSignatureValid , ServerCertVerified , ServerCertVerifier };
use rustls::crypto::{ CryptoProvider , aws_lc_rs , verify_tls13_signature };
use rustls::pki_types::{ CertificateDer , PrivatePkcs8KeyDer , ServerName , UnixTime };
use rustls::{ CertificateError , ClientConfig , DigitallySignedStruct , Error , ServerConfig , SignatureScheme };

use crate::encryption;
use crate::errors::Result;
use crate::models::links::Own;

fn provider() -> Arc<CryptoProvider> {
	Arc::new( aws_lc_rs::default_provider() )
}

/// A new certificate and its key, both in base64.
pub fn make_certificate() -> Result<( String , String )> {
	let made = rcgen::generate_simple_self_signed( vec![ "restic-browser".to_string() ] )?;
	Ok( ( encryption::base64( made.cert.der() ) , encryption::base64( &made.signing_key.serialize_der() ) ) )
}

fn der( text: &str ) -> Result<Vec<u8>> {
	encryption::from_base64( text ).context( "the certificate of the link port does not read" )
}

/// What the other servers know the certificate by.
pub fn fingerprint( own: &Own ) -> Result<String> {
	Ok( encryption::sha256_hex( &der( &own.certificate )? ) )
}

pub fn server( own: &Own ) -> Result<Arc<ServerConfig>> {
	let ( certificate , key ) = ( CertificateDer::from( der( &own.certificate )? ) , PrivatePkcs8KeyDer::from( der( &own.key )? ) );
	let config = ServerConfig::builder_with_provider( provider() )
		.with_protocol_versions( &[ &rustls::version::TLS13 ] )?
		.with_no_client_auth()
		.with_single_cert( vec![ certificate ] , key.into() )?;
	Ok( Arc::new( config ) )
}

/// Accepts only the certificate with this hash.
pub fn pinned( fingerprint: &str ) -> Result<ClientConfig> {
	anyhow::ensure!( fingerprint.len() == 64 , "there is no certificate to know the other server by" );
	with( Some( fingerprint.to_string() ) )
}

/// Accepts any. Only to ask who is there: nothing secret may be sent.
pub fn anyone() -> Result<ClientConfig> {
	with( None )
}

fn with( fingerprint: Option<String> ) -> Result<ClientConfig> {
	let provider = provider();
	Ok( ClientConfig::builder_with_provider( provider.clone() )
		.with_protocol_versions( &[ &rustls::version::TLS13 ] )?
		.dangerous()
		.with_custom_certificate_verifier( Arc::new( Known { fingerprint , provider } ) )
		.with_no_client_auth() )
}

#[derive( Debug )]
struct Known {
	fingerprint: Option<String>,
	provider: Arc<CryptoProvider>,
}

impl ServerCertVerifier for Known {
	fn verify_server_cert(
		&self,
		end_entity: &CertificateDer<'_>,
		_intermediates: &[ CertificateDer<'_> ],
		_server_name: &ServerName<'_>,
		_ocsp_response: &[ u8 ],
		_now: UnixTime,
	) -> std::result::Result<ServerCertVerified , Error> {
		let is_known = self.fingerprint.as_ref().is_none_or( |known| encryption::same( known , &encryption::sha256_hex( end_entity ) ) );
		if is_known { Ok( ServerCertVerified::assertion() ) } else { Err( CertificateError::ApplicationVerificationFailure.into() ) }
	}

	fn verify_tls12_signature( &self , _: &[ u8 ] , _: &CertificateDer<'_> , _: &DigitallySignedStruct ) -> std::result::Result<HandshakeSignatureValid , Error> {
		Err( Error::General( "only TLS 1.3 is used here".into() ) )
	}

	/// That it has the key of the certificate too.
	fn verify_tls13_signature(
		&self,
		message: &[ u8 ],
		cert: &CertificateDer<'_>,
		dss: &DigitallySignedStruct,
	) -> std::result::Result<HandshakeSignatureValid , Error> {
		verify_tls13_signature( message , cert , dss , &self.provider.signature_verification_algorithms )
	}

	fn supported_verify_schemes( &self ) -> Vec<SignatureScheme> {
		self.provider.signature_verification_algorithms.supported_schemes()
	}
}
