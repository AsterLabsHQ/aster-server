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
)

func loadMemberOIDC(plainHTTP bool) (api.MemberOIDC, error) {
	config := memberoidc.Config{
		Issuer:            os.Getenv("ONES_OIDC_ISSUER"),
		ClientID:          os.Getenv("ONES_OIDC_CLIENT_ID"),
		ClientSecret:      os.Getenv("ONES_OIDC_CLIENT_SECRET"),
		RedirectURL:       os.Getenv("ONES_OIDC_REDIRECT_URL"),
		AllowLoopbackHTTP: plainHTTP,
	}
	caFile := os.Getenv("ONES_OIDC_CA_FILE")
	if caFile != "" && (config.Issuer == "" || config.ClientID == "" || config.ClientSecret == "" || config.RedirectURL == "") {
		return nil, operatorInputError("ONES_OIDC_CA_FILE requires issuer, client ID, client secret and redirect URL")
	}
	if config.Issuer == "" && config.ClientID == "" && config.ClientSecret == "" && config.RedirectURL == "" {
		return nil, nil
	}
	redirect, err := url.Parse(config.RedirectURL)
	if err != nil || redirect.EscapedPath() != api.MemberOIDCCallbackPath {
		return nil, operatorInputError("ONES_OIDC_REDIRECT_URL must use the Ones member login callback path")
	}
	if caFile != "" {
		config.HTTPClient, err = memberOIDCHTTPClientWithCA(caFile)
		if err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return memberoidc.New(ctx, config)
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
