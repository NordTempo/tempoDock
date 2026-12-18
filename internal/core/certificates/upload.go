package certificates

import (
	"bytes"
	"cmp"
	"crypto"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/NordTempo/tempoDock/internal/hostnames"
)

const (
	maxChain = 64 << 10
	maxKey   = 16 << 10
)

type parsedCert struct {
	leaf        *x509.Certificate
	notAfter    time.Time
	names       []string
	chainPEM    []byte
	keyPEM      []byte
	fingerprint string
	issuer      string
	public      bool
}

func parseUpload(chainPEM, keyPEM string, at time.Time, roots *x509.CertPool) (parsedCert, error) {
	switch {
	case strings.TrimSpace(chainPEM) == "":
		return parsedCert{}, invalid("the certificate chain is empty; give the PEM file with the certificate and its intermediates (often fullchain.pem)")
	case strings.TrimSpace(keyPEM) == "":
		return parsedCert{}, invalid("the private key is empty; give the PEM file with the certificate's key (often privkey.pem or key.pem)")
	case len(chainPEM) > maxChain:
		return parsedCert{}, invalid("the certificate chain is larger than %d KB; give the leaf and its intermediates only", maxChain>>10)
	case len(keyPEM) > maxKey:
		return parsedCert{}, invalid("the private key is larger than %d KB; give one key in PEM", maxKey>>10)
	}
	var certs []*x509.Certificate
	rest := []byte(chainPEM)
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			if strings.Contains(b.Type, "PRIVATE KEY") {
				return parsedCert{}, invalid("the certificate chain holds a private key; give the key separately (--key) and only certificates in the chain")
			}
			return parsedCert{}, invalid("the certificate chain holds a %q block; give only CERTIFICATE blocks", b.Type)
		}
		cert, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return parsedCert{}, invalid("certificate %d of the chain doesn't parse: %v", len(certs)+1, err)
		}
		certs = append(certs, cert)
	}
	if len(certs) == 0 {
		return parsedCert{}, invalid("the certificate chain holds no PEM certificate; it should start with -----BEGIN CERTIFICATE-----")
	}

	key, err := parseKey([]byte(keyPEM))
	if err != nil {
		return parsedCert{}, err
	}
	pub, ok := key.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok {
		return parsedCert{}, invalid("the private key's type isn't supported; use an RSA, ECDSA or Ed25519 key")
	}
	li := slices.IndexFunc(certs, func(c *x509.Certificate) bool { return pub.Equal(c.PublicKey) })
	if li < 0 {
		return parsedCert{}, invalid("the private key doesn't belong to any certificate in the chain; check that the key and the certificate come from the same request")
	}
	leaf := certs[li]
	chain := []*x509.Certificate{leaf}
	left := slices.Delete(slices.Clone(certs), li, li+1)
	for cur := leaf; len(left) > 0; {
		i := slices.IndexFunc(left, func(p *x509.Certificate) bool {
			return bytes.Equal(cur.RawIssuer, p.RawSubject) && cur.CheckSignatureFrom(p) == nil
		})
		if i < 0 {
			break
		}
		cur = left[i]
		chain = append(chain, cur)
		left = slices.Delete(left, i, i+1)
	}
	if len(left) > 0 {
		return parsedCert{}, invalid("the chain holds %s, which didn't issue the certificate or any of its issuers; remove it", certName(left[0]))
	}

	for i, ic := range chain[1:] {
		root := i == len(chain)-2 && bytes.Equal(ic.RawIssuer, ic.RawSubject) && ic.CheckSignatureFrom(ic) == nil
		if !root && (!at.Before(ic.NotAfter) || at.Before(ic.NotBefore)) {
			return parsedCert{}, invalid("the chain's %s isn't valid now (%s to %s); get the current intermediates from the CA", certName(ic)[4:], ic.NotBefore.UTC().Format(time.DateOnly), ic.NotAfter.UTC().Format(time.DateOnly))
		}
	}

	var names []string
	for _, n := range leaf.DNSNames {
		if strings.ContainsFunc(n, unicode.IsSpace) || strings.HasSuffix(n, ".") {
			continue
		}
		n = strings.ToLower(n)
		if _, err := hostnames.Normalize(strings.TrimPrefix(n, "*.")); err == nil && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return parsedCert{}, invalid("the certificate names no DNS hostname (subject alternative name); Dock serves certificates by hostname, so request one with the domains in it")
	}
	switch {
	case !at.Before(leaf.NotAfter):
		return parsedCert{}, invalid("the certificate expired on %s; upload its renewal", leaf.NotAfter.UTC().Format(time.DateOnly))
	case at.Before(leaf.NotBefore):
		return parsedCert{}, invalid("the certificate isn't valid until %s; upload it then, or check the server's clock", leaf.NotBefore.UTC().Format(time.DateTime))
	}

	if !servesTLS(leaf) {
		return parsedCert{}, invalid("the certificate's extended key usage doesn't include server authentication (it may be for client authentication only), so browsers would refuse it; request one for TLS server authentication (serverAuth)")
	}
	for _, ic := range chain[1:] {
		if !servesTLS(ic) {
			return parsedCert{}, invalid("the chain's %s may not issue server certificates (its extended key usage leaves out serverAuth); get the CA's intermediates for TLS server certificates", certName(ic)[4:])
		}
	}

	var out bytes.Buffer
	for _, c := range chain {
		_ = pem.Encode(&out, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return parsedCert{}, invalid("the private key can't be stored: %v", err)
	}
	keyOut := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if _, err := tls.X509KeyPair(out.Bytes(), keyOut); err != nil {
		return parsedCert{}, invalid("the certificate and key don't make a working pair: %v", err)
	}
	inter := x509.NewCertPool()
	for _, c := range chain[1:] {
		inter.AddCert(c)
	}
	_, verr := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: at})
	sum := sha256.Sum256(leaf.Raw)
	end := leaf.NotAfter
	for i, ic := range chain[1:] {
		root := i == len(chain)-2 && bytes.Equal(ic.RawIssuer, ic.RawSubject) && ic.CheckSignatureFrom(ic) == nil
		if !root && ic.NotAfter.Before(end) {
			end = ic.NotAfter
		}
	}
	return parsedCert{
		leaf: leaf, notAfter: end, names: names, chainPEM: out.Bytes(), keyPEM: keyOut,
		fingerprint: hex.EncodeToString(sum[:]), issuer: issuerName(leaf), public: verr == nil,
	}, nil
}

func servesTLS(c *x509.Certificate) bool {
	if len(c.ExtKeyUsage) == 0 && len(c.UnknownExtKeyUsage) == 0 {
		return true
	}
	return slices.ContainsFunc(c.ExtKeyUsage, func(u x509.ExtKeyUsage) bool {
		return u == x509.ExtKeyUsageServerAuth || u == x509.ExtKeyUsageAny
	})
}

func parseKey(data []byte) (crypto.Signer, error) {
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			return nil, invalid("the private key holds no PEM key; it should start with -----BEGIN PRIVATE KEY----- (or RSA or EC PRIVATE KEY)")
		}
		var key any
		var err error
		switch b.Type {
		case "PRIVATE KEY":
			key, err = x509.ParsePKCS8PrivateKey(b.Bytes)
		case "RSA PRIVATE KEY":
			key, err = x509.ParsePKCS1PrivateKey(b.Bytes)
		case "EC PRIVATE KEY":
			key, err = x509.ParseECPrivateKey(b.Bytes)
		case "ENCRYPTED PRIVATE KEY":
			return nil, invalid("the private key is encrypted; decrypt it first (openssl pkey -in key.pem -out plain.pem) and upload that")
		case "CERTIFICATE":
			return nil, invalid("the key file holds a certificate; give the private key there and the certificates as the chain")
		default:
			continue
		}
		if err != nil {
			return nil, invalid("the private key doesn't parse: %v", err)
		}
		s, ok := key.(crypto.Signer)
		if !ok {
			return nil, invalid("the private key's type isn't supported; use an RSA, ECDSA or Ed25519 key")
		}
		return s, nil
	}
}

func issuerName(c *x509.Certificate) string {
	name := c.Issuer.String()
	switch {
	case c.Issuer.CommonName != "":
		name = c.Issuer.CommonName
	case len(c.Issuer.Organization) > 0:
		name = c.Issuer.Organization[0]
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
}

func certName(c *x509.Certificate) string {
	return "the certificate for " + cmp.Or(c.Subject.CommonName, c.Subject.String(), "an unnamed subject")
}
