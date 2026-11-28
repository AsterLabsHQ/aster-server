// Package ent maps existing PostgreSQL tables for store operations. Versioned
// SQL migrations own their schema, including keys, checks, and identities.
package ent

//go:generate go -C ./cmd/entgenerate run .
