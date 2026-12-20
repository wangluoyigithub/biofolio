package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestMCPDiscoveryOverStdio(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list","params":{}}`,
		`{"jsonrpc":"2.0","id":4,"method":"prompts/list","params":{}}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := (&bridge{base: "http://127.0.0.1:1"}).loop(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d responses: %s", len(lines), out.String())
	}
	for _, line := range lines {
		var response rpcResponse
		if err := json.Unmarshal([]byte(line), &response); err != nil || response.Error != nil || response.Result == nil {
			t.Fatalf("bad response: %s", line)
		}
	}
}

func TestMCPRejectsPublicURL(t *testing.T) {
	t.Setenv("BIOFOLIO_URL", "https://example.com/biology")
	if _, err := newBridge(); err == nil {
		t.Fatal("public HTTPS URL should be rejected")
	}
}
