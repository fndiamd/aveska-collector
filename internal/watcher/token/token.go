// Package token makes and hashes watcher tokens. Only the SHA-256 hash is
// stored; tokens carry 256 random bits, so a plain hash is enough and lookups
// stay a single indexed query.
package token

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
)

// Token prefixes. The prefix tells which side a token belongs to, so a
// token of one kind is turned away before any lookup.
const (
	// PrefixVPS marks tokens a collector uses for heartbeats.
	PrefixVPS = "vps_"
	// PrefixDevice marks tokens of a paired phone.
	PrefixDevice = "dev_"
)

// New returns a fresh token with the given prefix.
func New(prefix string) string {
	b := make([]byte, 32)
	rand.Read(b) // never fails on Linux
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// HasPrefix reports whether t is a token of the kind marked by prefix.
func HasPrefix(t, prefix string) bool { return strings.HasPrefix(t, prefix) }

// Hash returns the value stored in the database.
func Hash(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

// FromHeader extracts the token of an "Authorization: Bearer ..." header.
func FromHeader(h string) (string, bool) {
	t, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || t == "" || len(t) > 256 || strings.ContainsAny(t, " \t") {
		return "", false
	}
	return t, true
}
