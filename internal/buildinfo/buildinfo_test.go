package buildinfo

import "testing"

func TestCurrent(t *testing.T) {
	orig := Version
	t.Cleanup(func() { Version = orig })

	Version = "v1.2.3"
	if got := Current(); got != "v1.2.3" {
		t.Fatalf("Current() = %q, want v1.2.3", got)
	}

	Version = "dev"
	if got := Current(); got == "" {
		t.Fatal("Current() returned empty string")
	}
}
