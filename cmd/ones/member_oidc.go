package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/url"
	"os"
	"time"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/memberoidc"
	platformconfig "ones.local/backend/internal/platform/config"
)

func loadMemberOIDC(cfg platformconfig.OIDCConfig, plainHTTP bool) (api.MemberOIDC, error) {
	oidcConfig := memberoidc.Config{
		Issuer:            cfg.Issuer,
		ClientID:          cfg.ClientID,
		ClientSecret:      cfg.ClientSecret.Value(),
		RedirectURL:       cfg.RedirectURL,
		AllowLoopbackHTTP: plainHTTP,
	}
	caFile := cfg.CAFile
	if caFile != "" && (oidcConfig.Issuer == "" || oidcConfig.ClientID == "" || oidcConfig.ClientSecret == "" || oidcConfig.RedirectURL == "") {
		return nil, operatorInputError("ONES_OIDC_CA_FILE requires issuer, client ID, client secret and redirect URL")
	}
	if oidcConfig.Issuer == "" && oidcConfig.ClientID == "" && oidcConfig.ClientSecret == "" && oidcConfig.RedirectURL == "" {
		return nil, nil
	}
	redirect, err := url.Parse(oidcConfig.RedirectURL)
	if err != nil || redirect.EscapedPath() != api.MemberOIDCCallbackPath {
		return nil, operatorInputError("ONES_OIDC_REDIRECT_URL must use the Ones member login callback path")
	}
	if caFile != "" {
		oidcConfig.HTTPClient, err = memberOIDCHTTPClientWithCA(caFile)
		if err != nil {
			return nil, err
		}
	}
	discoveryTimeout := cfg.DiscoveryTimeout
	if discoveryTimeout <= 0 {
		discoveryTimeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), discoveryTimeout)
	defer cancel()
	return memberoidc.New(ctx, oidcConfig)
}

func memberOIDCHTTPClientWithCA(path string) (*http.Client, error) {
	certificates, err := os.ReadFile(path)
	if err != nil {
		return nil, operatorInputError("could not read the PEM CA bundle configured by ONES_OIDC_CA_FILE")
	}
	rootCAs, err := x509.SystemCertPool()
	if err != nil {
		return nil, operatorInputError("could not load system roots for ONES_OIDC_CA_FILE")
	}
	if !rootCAs.AppendCertsFromPEM(certificates) {
		return nil, operatorInputError("ONES_OIDC_CA_FILE must contain at least one PEM certificate")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.RootCAs = rootCAs
	return &http.Client{Transport: transport}, nil
}
