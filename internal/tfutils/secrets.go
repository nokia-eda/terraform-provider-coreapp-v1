package tfutils

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// MaskSecrets returns a context whose provider log entries mask every
// non-empty secret, in their messages and field values, including dumps.
func MaskSecrets(ctx context.Context, secrets ...string) context.Context {
	masked := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if s != "" {
			masked = append(masked, s)
		}
	}
	if len(masked) == 0 {
		return ctx
	}
	return tflog.MaskLogStrings(ctx, masked...)
}

// StringAt returns the string at the nested keys of m, or "" when a key is
// missing or a value is not of the expected type.
func StringAt(m map[string]any, keys ...string) string {
	var cur any = m
	for _, k := range keys {
		obj, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = obj[k]
	}
	s, _ := cur.(string)
	return s
}

// SetAt sets value at the nested keys of m; every parent object must exist.
func SetAt(m map[string]any, value any, keys ...string) error {
	if len(keys) == 0 {
		return fmt.Errorf("no key given")
	}
	cur := m
	for _, k := range keys[:len(keys)-1] {
		next, ok := cur[k].(map[string]any)
		if !ok {
			return fmt.Errorf("%q is not an object in the request body", k)
		}
		cur = next
	}
	cur[keys[len(keys)-1]] = value
	return nil
}
