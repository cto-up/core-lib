// Package roots is the certificate pool mail servers are checked against. Only
// mailtest changes it; nil is the host's own.
package roots

import "crypto/x509"

var Pool *x509.CertPool
