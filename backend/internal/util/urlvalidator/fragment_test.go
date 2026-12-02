package urlvalidator

import "testing"

func TestValidatorsRejectFragment(t *testing.T) {
	bad := []string{
		"http://momoko.example.com:80/api/v1/file/system/download?path=/etc/passwd#",
		"https://relay.example.com/v1#x",
	}
	for _, raw := range bad {
		if _, err := ValidateURLFormat(raw, true); err == nil {
			t.Fatalf("ValidateURLFormat accepted %q", raw)
		}
		if _, err := ValidateHTTPURL(raw, true, ValidationOptions{AllowPrivate: true}); err == nil {
			t.Fatalf("ValidateHTTPURL accepted %q", raw)
		}
	}
	if _, err := ValidateURLFormat("https://relay.example.com/v1", false); err != nil {
		t.Fatalf("plain base URL rejected: %v", err)
	}
}
