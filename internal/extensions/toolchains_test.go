package extensions

import "testing"

func TestToolchainPolicy(t *testing.T) {
	for _, tc := range []struct {
		spec            string
		strict, invalid bool
	}{
		{"toolchains: {gcc: {actions: [build]}}", false, false},
		{"toolchains: {gcc: {actions: [build], requireMatch: true}}", true, false},
		{"toolchains: {gcc: {actions: [build], requireHostVersion: true}}", true, false},
		{"gcc: {actions: [build], requireMatch: true}", true, false},
		{"toolchains: {unknown: {actions: [build]}}", false, true},
		{"toolchains: {gcc: {actions: [other]}}", false, true},
		{"gcc: {actions: [build]}\n  toolchains: {gcc: {actions: [build]}}", false, true},
	} {
		t.Run(tc.spec, func(t *testing.T) {
			files := map[string][]byte{"integration": []byte("hook"), "offload-extension.yaml": []byte(`apiVersion: offload.dev/v1
kind: Extension
metadata: {id: test/tools, version: 1.0.0}
compatibility: {core: "*"}
environment: {image: test}
actions: {build: {steps: [{argv: [build]}]}}
integration:
  script: native/script
  ` + tc.spec + "\n")}
			pkg, err := Parse(files, true)
			if tc.invalid {
				if err == nil {
					t.Fatal("invalid provider accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			policy, ok := pkg.Integration.Toolchains["gcc"]
			if !ok || policy.MustMatch() != tc.strict {
				t.Fatal(policy)
			}
		})
	}
}
