// Package secrets recognises files that hold keys and passwords, so they are
// not sent to a chat by mistake. It knows the common ones, by where they are
// and by what is in them. It can't know them all.
package secrets

import (
	"bytes"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	// Everything in these folders is for signing in somewhere.
	dirs = map[string]bool{
		".ssh": true, ".gnupg": true, ".aws": true, ".azure": true, ".kube": true, ".password-store": true,
	}
	names = map[string]string{
		".envrc": "environment settings", ".netrc": "sign-ins", "_netrc": "sign-ins", ".pgpass": "database passwords",
		".my.cnf": "database passwords", ".npmrc": "package manager sign-ins", ".yarnrc.yml": "package manager sign-ins",
		".pypirc": "package manager sign-ins", ".git-credentials": "git sign-ins", ".htpasswd": "passwords",
		".vault-token": "a Vault token", ".dockercfg": "registry sign-ins", ".credentials.json": "Claude Code's sign-in",
		".claude.json": "Claude Code's sign-in", "credentials": "credentials", "credentials.json": "credentials",
		"credentials.toml": "credentials", "client_secret.json": "credentials", "kubeconfig": "cluster sign-ins",
		"terraform.tfstate": "infrastructure secrets", "shadow": "passwords", "secrets.json": "secrets",
		"secrets.yml": "secrets", "secrets.yaml": "secrets", "secrets.toml": "secrets",
	}
	exts = map[string]string{
		".p12": "a private key", ".pfx": "a private key", ".jks": "private keys", ".keystore": "private keys",
		".kdbx": "a password store", ".ppk": "a private key", ".tfvars": "infrastructure secrets", ".env": "environment settings",
	}
	envRE    = regexp.MustCompile(`^\.env(?:[._-].*)?$`)
	envDocRE = regexp.MustCompile(`(?:example|sample|template|dist|defaults?)$`)
	sshKeyRE = regexp.MustCompile(`^id_(?:rsa|dsa|ecdsa|ed25519)(?:_sk)?$`)
	// These are only telling with the folder they are in.
	placesRE = regexp.MustCompile(`/\.config/gh/hosts\.yml$|/\.config/gcloud/|/\.docker/config\.json$|/\.local/share/keyrings/|/\.config/op/`)
)

// The tokens have fixed beginnings that nothing else uses. A pattern is only
// tried where one stands, which keeps a file of 50 MB quick to check.
var contents = []struct {
	what   string
	starts []string
	re     *regexp.Regexp // from the beginning on
}{
	{"a private key", []string{"-----BEGIN "}, regexp.MustCompile(`^-----BEGIN (?:[A-Z0-9]+ ){0,4}PRIVATE KEY(?: BLOCK)?-----`)},
	{"a private key", []string{"PuTTY-User-Key-File-"}, regexp.MustCompile(`^PuTTY-User-Key-File-\d`)},
	{"an AWS key", []string{"AKIA", "ASIA"}, regexp.MustCompile(`^A[KS]IA[0-9A-Z]{16}\b`)},
	{"a GitHub token", []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_"}, regexp.MustCompile(`^gh[pousr]_[A-Za-z0-9]{36}`)},
	{"a GitHub token", []string{"github_pat_"}, regexp.MustCompile(`^github_pat_[A-Za-z0-9_]{50}`)},
	{"a GitLab token", []string{"glpat-"}, regexp.MustCompile(`^glpat-[A-Za-z0-9_-]{20}`)},
	{"an Anthropic key", []string{"sk-ant-"}, regexp.MustCompile(`^sk-ant-[a-z0-9]+-[A-Za-z0-9_-]{40}`)},
	{"an OpenAI key", []string{"sk-proj-", "sk-svcacct-"}, regexp.MustCompile(`^sk-(?:proj|svcacct)-[A-Za-z0-9_-]{40}`)},
	{"a Slack token", []string{"xoxa-", "xoxb-", "xoxe-", "xoxo-", "xoxp-", "xoxr-", "xoxs-"}, regexp.MustCompile(`^xox[abeoprs]-[0-9A-Za-z-]{20}`)},
	{"a Stripe key", []string{"sk_live_", "rk_live_"}, regexp.MustCompile(`^[rs]k_live_[0-9A-Za-z]{24}`)},
	{"an npm token", []string{"npm_"}, regexp.MustCompile(`^npm_[A-Za-z0-9]{36}`)},
	{"a Telegram bot token", []string{":AA"}, regexp.MustCompile(`^:AA[A-Za-z0-9_-]{33}(?:[^A-Za-z0-9_-]|$)`)},
}

const longest = 200 // no pattern needs more than this

// In says what secret the file at path holds, or "". path is where the file
// really is, with links followed.
func In(path string, body []byte) string {
	name := strings.ToLower(filepath.Base(path))
	if strings.HasSuffix(name, ".pub") {
		return inside(body) // a public key, wherever it is
	}
	for _, dir := range strings.Split(filepath.Dir(path), string(filepath.Separator)) {
		if dirs[strings.ToLower(dir)] {
			return "sign-in data (it is in " + dir + ")"
		}
	}
	if envRE.MatchString(name) && !envDocRE.MatchString(name) {
		return "environment settings"
	}
	if what := names[name]; what != "" {
		return what
	}
	if what := exts[filepath.Ext(name)]; what != "" && !strings.HasSuffix(name, ".example.tfvars") {
		return what
	}
	if sshKeyRE.MatchString(name) {
		return "a private key"
	}
	if placesRE.MatchString(path) {
		return "sign-in data"
	}
	return inside(body)
}

func inside(body []byte) string {
	for _, c := range contents {
		for _, start := range c.starts {
			for at := 0; ; at++ {
				i := bytes.Index(body[at:], []byte(start))
				if i < 0 {
					break
				}
				at += i
				if stands(body[:at], start) && c.re.Match(body[at:min(at+longest, len(body))]) {
					return c.what
				}
			}
		}
	}
	return ""
}

// stands reports whether what is before a token's beginning allows for one: no
// letter or digit, or for a bot token its 8 to 10 digits.
func stands(before []byte, start string) bool {
	n := len(before)
	if start == ":AA" {
		digits := 0
		for digits < n && before[n-1-digits] >= '0' && before[n-1-digits] <= '9' {
			digits++
			if digits > 10 {
				return false
			}
		}
		return digits >= 8
	}
	if n == 0 || start[0] == '-' {
		return true
	}
	b := before[n-1]
	return !(b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b == '_')
}

// HexKeys are the hexadecimal runs in body that are 32 or 64 bytes long.
func HexKeys(body []byte) (out [][]byte) {
	for i := 0; i < len(body); i++ {
		from := i
		for i < len(body) && isHex(body[i]) {
			i++
		}
		if n := i - from; n == 64 || n == 128 {
			key := make([]byte, n/2)
			hex.Decode(key, body[from:i])
			out = append(out, key)
		}
	}
	return out
}

func isHex(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}
