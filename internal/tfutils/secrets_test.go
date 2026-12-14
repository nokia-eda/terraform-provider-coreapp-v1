package tfutils

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

func TestMaskSecrets(t *testing.T) {
	var out bytes.Buffer
	ctx := tflogtest.RootLogger(context.Background(), &out)
	ctx = MaskSecrets(ctx, "", "s3cr3t-a", "s3cr3t-b")

	tflog.Info(ctx, "message with s3cr3t-a", map[string]any{
		"body": `map[spec:map[password:s3cr3t-b]]`,
	})

	got := out.String()
	for _, secret := range []string{"s3cr3t-a", "s3cr3t-b"} {
		if strings.Contains(got, secret) {
			t.Errorf("log output contains %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "***") {
		t.Errorf("log output has no mask: %s", got)
	}
}

func TestMaskSecretsNone(t *testing.T) {
	ctx := context.Background()
	if MaskSecrets(ctx, "", "") != ctx {
		t.Error("MaskSecrets changed the context without a secret")
	}
}

func TestStringAt(t *testing.T) {
	m := map[string]any{"spec": map[string]any{"password": "pw", "count": 1}}
	tests := []struct {
		keys     []string
		expected string
	}{
		{[]string{"spec", "password"}, "pw"},
		{[]string{"spec", "count"}, ""},
		{[]string{"spec", "missing"}, ""},
		{[]string{"status", "password"}, ""},
		{[]string{"spec", "password", "deeper"}, ""},
	}
	for _, tt := range tests {
		if got := StringAt(m, tt.keys...); got != tt.expected {
			t.Errorf("StringAt(%v) = %q, want %q", tt.keys, got, tt.expected)
		}
	}
}

func TestSetAt(t *testing.T) {
	m := map[string]any{"spec": map[string]any{"username": "u"}}
	if err := SetAt(m, "pw", "spec", "password"); err != nil {
		t.Fatalf("SetAt() error = %v", err)
	}
	if got := StringAt(m, "spec", "password"); got != "pw" {
		t.Errorf("spec.password = %q, want %q", got, "pw")
	}
	if err := SetAt(m, "pw", "status", "password"); err == nil {
		t.Error("SetAt() without a parent object returned no error")
	}
	if err := SetAt(m, "pw"); err == nil {
		t.Error("SetAt() without a key returned no error")
	}
}
