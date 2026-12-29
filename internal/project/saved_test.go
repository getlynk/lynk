package project

import "testing"

func TestEnvInVault(t *testing.T) {
	v := book{Items: map[string]entry{".env\x00COLOR": {Raw: []byte("blue")}}}
	if !matchesBook(v, ".env", "COLOR=blue\n") || matchesBook(v, ".env", "COLOR=red\n") || matchesBook(v, ".env", "COLOR=blue\nOTHER=one\n") {
		t.Fatal("wrong vault comparison")
	}
}
