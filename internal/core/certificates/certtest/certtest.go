// Package certtest issues certificates for tests of uploaded
// certificates: a root and an intermediate under it, as an internal CA
// would.
package certtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"
)

// PKI is a test CA. Make one with New.
type PKI struct {
	T                 testing.TB
	Root, Inter       *x509.Certificate
	RootKey, InterKey *ecdsa.PrivateKey
}

// New returns a CA whose root and intermediate are valid for years.
func New(t testing.TB) *PKI {
	p := &PKI{T: t}
	p.Root, p.RootKey = p.Sign("Test Root CA", nil, true, nil, nil, time.Now().Add(-time.Hour), time.Now().Add(10*365*24*time.Hour))
	p.Inter, p.InterKey = p.Sign("Test Issuing CA", nil, true, p.Root, p.RootKey, time.Now().Add(-time.Hour), time.Now().Add(5*365*24*time.Hour))
	return p
}

// Sign makes a certificate for names, a CA's or a leaf's, signed by
// parent (nil: itself). eku, when given (even empty), replaces the
// extended key usage: serverAuth for a leaf, none for a CA.
func (p *PKI) Sign(cn string, names []string, ca bool, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, from, until time.Time, eku ...x509.ExtKeyUsage) (*x509.Certificate, *ecdsa.PrivateKey) {
	p.T.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn}, DNSNames: names,
		NotBefore: from, NotAfter: until, BasicConstraintsValid: true, IsCA: ca,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature,
	}
	if ca {
		tmpl.KeyUsage, tmpl.ExtKeyUsage = x509.KeyUsageCertSign, nil
	}
	if eku != nil {
		tmpl.ExtKeyUsage = eku
	}
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		p.T.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c, key
}

// Issue makes a leaf for names, signed by the intermediate.
func (p *PKI) Issue(names []string, from, until time.Time) (*x509.Certificate, *ecdsa.PrivateKey) {
	cn := "nameless"
	if len(names) > 0 {
		cn = names[0]
	}
	return p.Sign(cn, names, false, p.Inter, p.InterKey, from, until)
}

// Leaf issues a leaf for names valid from..until and returns its chain
// (leaf, intermediate) and key in PEM.
func (p *PKI) Leaf(names []string, from, until time.Time) (chain, key string) {
	c, k := p.Issue(names, from, until)
	return Certs(c, p.Inter), Key(p.T, k)
}

// Certs is cs in PEM, in order.
func Certs(cs ...*x509.Certificate) string {
	var b strings.Builder
	for _, c := range cs {
		b.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
	}
	return b.String()
}

// Key is k in PEM.
func Key(t testing.TB, k *ecdsa.PrivateKey) string {
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))
}
