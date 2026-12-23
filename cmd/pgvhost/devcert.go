package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	devCertificateLife = 365 * 24 * time.Hour
	publicFileMode     = 0o644
	privateFileMode    = 0o600
	directoryMode      = 0o755

	caFile   = "ca.pem"
	certFile = "cert.pem"
	keyFile  = "key.pem"
)

var devFiles = []string{caFile, certFile, keyFile}

// writeDevCertificate writes ca.pem, cert.pem and key.pem. The CA's own key is thrown away.
// Files already there are kept, and never written over.
func writeDevCertificate(dir string, names []string) error {
	var present []string
	for _, name := range devFiles {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			present = append(present, name)
		}
	}
	if len(present) == len(devFiles) {
		fmt.Println("pgvhost: kept the certificate in", dir)
		return nil
	}
	if len(present) > 0 {
		return fmt.Errorf("%s holds only %v of %v: remove them or name another folder", dir, present, devFiles)
	}
	if err := os.MkdirAll(dir, directoryMode); err != nil {
		return err
	}
	now := time.Now()
	authority := &x509.Certificate{
		Subject:   pkix.Name{CommonName: "pgvhost local CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(devCertificateLife),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	leaf := &x509.Certificate{
		Subject:   pkix.Name{CommonName: names[0]},
		DNSNames:  names,
		NotBefore: authority.NotBefore, NotAfter: authority.NotAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	authorityKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	authorityDER, err := x509.CreateCertificate(rand.Reader, authority, authority, authorityKey.Public(), authorityKey)
	if err != nil {
		return err
	}
	signer, err := x509.ParseCertificate(authorityDER)
	if err != nil {
		return err
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, signer, leafKey.Public(), authorityKey)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return err
	}
	if err := writePEM(filepath.Join(dir, keyFile), "PRIVATE KEY", keyDER, privateFileMode); err != nil {
		return err
	}
	if err := writePEM(filepath.Join(dir, caFile), "CERTIFICATE", authorityDER, publicFileMode); err != nil {
		return err
	}
	return writePEM(filepath.Join(dir, certFile), "CERTIFICATE", leafDER, publicFileMode)
}

func writePEM(path, kind string, der []byte, mode fs.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	return errors.Join(pem.Encode(file, &pem.Block{Type: kind, Bytes: der}), file.Close())
}
