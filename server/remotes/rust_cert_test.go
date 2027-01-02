package remotes

import (
	x509 "crypto/x509"
	base64 "encoding/base64"
	testing "testing"

	models "resticbrowser/server/models"
)

// What the Rust version stored in LinkOwn: a certificate and key made by
// rcgen 0.14 (generate_simple_self_signed), in base64, and its fingerprint as
// the Rust version worked it out.
const (
	rustCertificate = "MIIBoDCCASagAwIBAgIUdWPzZnC1+ndkE19B3+G5lt2FKRQwCgYIKoZIzj0EAwMwITEfMB0GA1UEAwwWcmNnZW4gc2VsZiBzaWduZWQgY2VydDAgFw03NTAxMDEwMDAwMDBaGA80MDk2MDEwMTAwMDAwMFowITEfMB0GA1UEAwwWcmNnZW4gc2VsZiBzaWduZWQgY2VydDB2MBAGByqGSM49AgEGBSuBBAAiA2IABK7+ASA1+k1KxVphMsFYoyEru3kLW203MgJJdR/JZgK7CIGjd6mbL9IbnrPZNAauqNwyclHDompjPefbQHYFNtYlsqkH1aHlxtnuV6vu0m8V+lZLJRxYB7DAyqxHiQiVmqMdMBswGQYDVR0RBBIwEIIOcmVzdGljLWJyb3dzZXIwCgYIKoZIzj0EAwMDaAAwZQIwfYAI14TT6lYIo07ZqFE0RpBuqLZXpUd/vWCtNX6aOfyXDykH+nsF8fRB2pcvSyuXAjEAkhpoD4X6N34KeodNaYVH30P9hil7y3wTyf6qkjKyJql3mOAxu8PAyt7m7T/2ABXM"
	rustKey         = "MIG2AgEAMBAGByqGSM49AgEGBSuBBAAiBIGeMIGbAgEBBDBRm79XOyKsJ2CfJ4KRaey1rF2SH7z7JgFJ5qpv507rLC+S5zbuu5p11Cjs+X7lnPmhZANiAASu/gEgNfpNSsVaYTLBWKMhK7t5C1ttNzICSXUfyWYCuwiBo3epmy/SG56z2TQGrqjcMnJRw6JqYz3n20B2BTbWJbKpB9Wh5cbZ7ler7tJvFfpWSyUcWAewwMqsR4kIlZo="
	rustFingerprint = "85976be68b5a9c65d37bc7c00b62fde1c4dcd528b9afe0a2a6fa661744d4a87d"
)

func TestTheCertificateTheRustVersionMadeLoadsAndIsKnownByTheSameHash( t *testing.T ) {
	own := &models.LinkOwn{ ID: "abcdefgh1" , Certificate: rustCertificate , Key: rustKey }
	fingerprint , err := Fingerprint( own )
	if err != nil || fingerprint != rustFingerprint { t.Fatalf( "fingerprint %q, %v" , fingerprint , err ) }
	server , err := ServerTLS( own )
	if err != nil { t.Fatal( err ) }
	client , _ := pinned( rustFingerprint )
	if client_err , server_err := handshake( server , client ) ; client_err != nil || server_err != nil { t.Errorf( "the certificate of the Rust version was refused: %v, %v" , client_err , server_err ) }
	// And one made here is of the same kind.
	made := newOwn( t )
	der , _ := base64.StdEncoding.DecodeString( made.Certificate )
	rust_der , _ := base64.StdEncoding.DecodeString( rustCertificate )
	ours , _ := x509.ParseCertificate( der )
	theirs , _ := x509.ParseCertificate( rust_der )
	if ours.SignatureAlgorithm != theirs.SignatureAlgorithm || ours.PublicKeyAlgorithm != theirs.PublicKeyAlgorithm || ours.Subject.String() != theirs.Subject.String() || ours.NotAfter.Year() != theirs.NotAfter.Year() || ours.NotBefore.Year() != theirs.NotBefore.Year() {
		t.Errorf( "made %v %v %q, Rust %v %v %q" , ours.SignatureAlgorithm , ours.PublicKeyAlgorithm , ours.Subject , theirs.SignatureAlgorithm , theirs.PublicKeyAlgorithm , theirs.Subject )
	}
	if len( ours.DNSNames ) != 1 || ours.DNSNames[ 0 ] != theirs.DNSNames[ 0 ] { t.Errorf( "names %v, %v" , ours.DNSNames , theirs.DNSNames ) }
}
