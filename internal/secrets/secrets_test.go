package secrets

import (
	"strings"
	"testing"
)

func TestIn(t *testing.T) {
	x := func(n int) string { return strings.Repeat("a1B2", n/4+1)[:n] }
	for _, c := range []struct{ path, body, want string }{
		{"/w/app/.env", "A=1", "environment settings"},
		{"/w/app/.env.production", "", "environment settings"},
		{"/w/app/prod.env", "", "environment settings"},
		{"/w/app/.ENV.local", "", "environment settings"},
		{"/w/app/.env.example", "A=1", ""},
		{"/h/.ssh/config", "", "sign-in data (it is in .ssh)"},
		{"/h/.ssh/id_ed25519.pub", "ssh-ed25519 AAAA", ""},
		{"/w/id_rsa", "", "a private key"},
		{"/h/.aws/credentials", "", "sign-in data (it is in .aws)"},
		{"/h/.config/gh/hosts.yml", "", "sign-in data"},
		{"/w/ansible/hosts.yml", "", ""},
		{"/h/.docker/config.json", "", "sign-in data"},
		{"/w/app/.docker/nginx.conf", "", ""},
		{"/w/deploy/gcloud/run.yaml", "", ""},
		{"/h/.claude/.credentials.json", "", "Claude Code's sign-in"},
		{"/w/cert.pfx", "", "a private key"},
		// Whatever it is called.
		{"/w/notes.txt", "-----BEGIN OPENSSH PRIVATE KEY-----\nabc", "a private key"},
		{"/w/notes.txt", "-----BEGIN PGP PRIVATE KEY BLOCK-----", "a private key"},
		{"/w/sa.json", `{"private_key":"-----BEGIN PRIVATE KEY-----\nabc"}`, "a private key"},
		{"/w/cert.pem", "-----BEGIN CERTIFICATE-----", ""},
		{"/w/log.txt", "key AKIA" + strings.ToUpper(x(16)) + " used", "an AWS key"},
		{"/w/log.txt", "ghp_" + x(36), "a GitHub token"},
		{"/w/log.txt", "sk-ant-api03-" + x(60), "an Anthropic key"},
		{"/w/log.txt", "123456789:AA" + x(33), "a Telegram bot token"},
		{"/w/log.txt", "bot12345678901234:AA" + x(33), ""},
		{"/w/log.txt", "myAKIA" + strings.ToUpper(x(16)), ""},
		{"/w/log.txt", "npm_ npm_ npm_" + x(36), "an npm token"},
		{"/w/report.csv", "name,total\nx,1\n", ""},
		{"/w/environment.md", "set API_KEY=your-key", ""},
		{"/w/src/secrets.go", "package x", ""},
	} {
		if got := In(c.path, []byte(c.body)); got != c.want {
			t.Errorf("%s: %q, want %q", c.path, got, c.want)
		}
	}
}

func TestHexKeys(t *testing.T) {
	k := strings.Repeat("0aF3", 16)
	if got := HexKeys([]byte("x " + k + "\n" + k + k + " " + k[1:] + " " + k + "0 " + k)); len(got) != 3 || len(got[0]) != 32 || len(got[1]) != 64 {
		t.Errorf("%x", got)
	}
}
