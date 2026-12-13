package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"
)

const (
	imageDir = "/var/lib/aster-media/images"
	workDir  = "/var/lib/aster-media/attempts"
	keyDir   = "/etc/aster-media"
)

var (
	digestPattern   = regexp.MustCompile("^[a-f0-9]{64}$")
	recipePattern   = regexp.MustCompile("^[a-z][a-z0-9-]{0,62}$")
	attemptPattern  = regexp.MustCompile("^[a-f0-9]{32}$")
	filenamePattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$")
)

type config struct {
	Listen         string
	CoordinatorDNS string
	Recipes        map[string]string // immutable recipe ID -> image SHA-256 hex
	CPUs           int
	MemoryMiB      int64
	OutputMiB      int64
	InputMiB       int64
	TimeoutSeconds int64
}

func (c config) timeout() time.Duration { return time.Duration(c.TimeoutSeconds) * time.Second }

func readConfig(r io.Reader) (config, error) {
	c := config{Listen: "127.0.0.1:9443", CPUs: 2, MemoryMiB: 2048, OutputMiB: 2200, InputMiB: 20480, TimeoutSeconds: 1800}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, err
	}
	if dec.Decode(new(any)) != io.EOF {
		return c, errors.New("unexpected configuration suffix")
	}
	if c.Listen == "" || c.CoordinatorDNS == "" || len(c.Recipes) == 0 || c.CPUs < 1 || c.CPUs > 256 ||
		c.MemoryMiB < 64 || c.MemoryMiB > 1<<20 || c.OutputMiB < 1 || c.OutputMiB > 1<<20 ||
		c.InputMiB < 1 || c.InputMiB > 1<<24 || c.TimeoutSeconds < 1 || c.TimeoutSeconds > 86400 {
		return c, errors.New("invalid launcher settings")
	}
	for recipe, digest := range c.Recipes {
		if !recipePattern.MatchString(recipe) || !digestPattern.MatchString(digest) {
			return c, fmt.Errorf("invalid recipe %q", recipe)
		}
	}
	return c, nil
}

func clientPolicy(name string, ca []byte) (*tls.Config, error) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("invalid coordinator CA")
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs:  roots,
		VerifyConnection: func(s tls.ConnectionState) error {
			// Only this exact DNS SAN under the private client CA may act as coordinator.
			for _, san := range s.PeerCertificates[0].DNSNames {
				if san == name {
					return nil
				}
			}
			return errors.New("unauthorized coordinator")
		},
	}, nil
}

func loadTLS(name string) (*tls.Config, error) {
	ca, err := os.ReadFile(keyDir + "/coordinator-ca.crt")
	if err != nil {
		return nil, err
	}
	return clientPolicy(name, ca)
}
