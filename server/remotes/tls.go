package remotes

import (
	ecdsa "crypto/ecdsa"
	elliptic "crypto/elliptic"
	rand "crypto/rand"
	tls "crypto/tls"
	x509 "crypto/x509"
	pkix "crypto/x509/pkix"
	base64 "encoding/base64"
	errors "errors"
	big "math/big"
	time "time"

	encryption "resticbrowser/server/encryption"
	models "resticbrowser/server/models"
)

// The certificate of the link port. Nobody vouches for it: the other server
// knows it by its hash, which came with the code.

// makeCertificate is a new certificate and its key, both in base64. It is made
// as the Rust version made it (rcgen): ECDSA P-384, valid for good, for the name
// restic-browser, so that the two read each other's.
func makeCertificate() ( certificate string , key string , err error ) {
	private , err := ecdsa.GenerateKey( elliptic.P384() , rand.Reader )
	if err != nil { return }
	serial , err := rand.Int( rand.Reader , new( big.Int ).Lsh( big.NewInt( 1 ) , 126 ) )
	if err != nil { return }
	template := &x509.Certificate{
		SerialNumber: serial.Add( serial , big.NewInt( 1 ) ),
		Subject: pkix.Name{ CommonName: "rcgen self signed cert" },
		NotBefore: time.Date( 1975 , 1 , 1 , 0 , 0 , 0 , 0 , time.UTC ),
		NotAfter: time.Date( 4096 , 1 , 1 , 0 , 0 , 0 , 0 , time.UTC ),
		DNSNames: []string{ "restic-browser" },
		SignatureAlgorithm: x509.ECDSAWithSHA384,
	}
	der , err := x509.CreateCertificate( rand.Reader , template , template , &private.PublicKey , private )
	if err != nil { return }
	private_der , err := x509.MarshalPKCS8PrivateKey( private )
	if err != nil { return }
	certificate , key = base64.StdEncoding.EncodeToString( der ) , base64.StdEncoding.EncodeToString( private_der )
	return
}

// derOf is the bytes of a certificate or key that is kept in base64.
func derOf( text string ) ( der []byte , err error ) {
	der , err = base64.StdEncoding.DecodeString( text )
	if err != nil { err = errors.New( "the certificate of the link port does not read" ) }
	return
}

// Fingerprint is what the other servers know the certificate by.
func Fingerprint( own *models.LinkOwn ) ( fingerprint string , err error ) {
	der , err := derOf( own.Certificate )
	if err != nil { return }
	fingerprint = encryption.Sha256Hex( string( der ) )
	return
}

// ServerTLS is what the link port speaks: TLS 1.3 with the certificate of this server.
func ServerTLS( own *models.LinkOwn ) ( config *tls.Config , err error ) {
	der , err := derOf( own.Certificate )
	if err != nil { return }
	key_der , err := derOf( own.Key )
	if err != nil { return }
	key , err := x509.ParsePKCS8PrivateKey( key_der )
	if err != nil {
		err = errors.New( "the key of the link port does not read" )
		return
	}
	config = &tls.Config{
		MinVersion: tls.VersionTLS13,
		MaxVersion: tls.VersionTLS13,
		Certificates: []tls.Certificate{ { Certificate: [][]byte{ der } , PrivateKey: key } },
	}
	return
}

// pinned accepts only the certificate with this hash. The handshake signature
// is still checked by TLS against the key of that certificate, so one that only
// has the certificate, and not its key, is turned away. VerifyConnection runs on
// a resumed session too, which VerifyPeerCertificate does not.
func pinned( fingerprint string ) ( config *tls.Config , err error ) {
	if len( fingerprint ) != 64 {
		err = errors.New( "there is no certificate to know the other server by" )
		return
	}
	config = &tls.Config{
		MinVersion: tls.VersionTLS13,
		MaxVersion: tls.VersionTLS13,
		// The certificate is not checked against any root: it is checked below.
		InsecureSkipVerify: true,
		VerifyConnection: func( state tls.ConnectionState ) ( err error ) {
			if len( state.PeerCertificates ) == 0 || encryption.ConstantTimeEqual( fingerprint , encryption.Sha256Hex( string( state.PeerCertificates[ 0 ].Raw ) ) ) == false {
				err = errors.New( "the certificate is not the one this server was linked with" )
			}
			return
		},
	}
	return
}

// anyone accepts any certificate. Only to ask who is there: nothing secret may
// be sent.
func anyone() ( config *tls.Config ) {
	config = &tls.Config{ MinVersion: tls.VersionTLS13 , MaxVersion: tls.VersionTLS13 , InsecureSkipVerify: true }
	return
}
