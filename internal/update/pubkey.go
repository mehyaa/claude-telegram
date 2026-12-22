package update

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"strings"
)

// PublicKeyHex is the ed25519 public key that verifies SHA256SUMS (Q87).
// Its private half is the GitHub Actions secret CTG_RELEASE_KEY. Replacing it
// takes two releases: one signed with the old key that carries the new one
// (ADR 0006), then releases signed with the new key. A fork puts its own here.
var PublicKeyHex = "32c28c2d1e665c68d071e92c5e0844b561a27d8e6fbf55343d24ab0b4a75bb30"

// CompiledKey returns the public key compiled into this binary.
func CompiledKey() (ed25519.PublicKey, error) {
	h := strings.TrimSpace(PublicKeyHex)
	if h == "" {
		return nil, fmt.Errorf("no release signing key compiled in; this build can't verify updates")
	}
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("compiled release public key is invalid")
	}
	return ed25519.PublicKey(b), nil
}
