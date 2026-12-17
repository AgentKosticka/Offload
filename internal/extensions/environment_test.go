package extensions

import (
	"encoding/json"
	"testing"

	"offload.dev/offload/internal/model"
)

func TestEnvironmentCapabilities(t *testing.T) {
	x := func(arch, version string) model.Environment {
		return model.Environment{Arch: arch, Image: "image-" + version, Provides: map[string]string{"runtime": version}}
	}
	m := Manifest{Environment: x("amd64", "1"), Environments: map[string]model.Environment{"b": x("amd64", "3"), "a": x("amd64", "2"), "other": x("arm64", "2")}, Requires: map[string]string{"runtime": ">=1"}}
	for _, tc := range []struct{ env, arch, rule, image string }{
		{"", "amd64", ">=1", "image-1"}, {"", "amd64", ">=2", "image-2"}, {"", "arm64", "2", "image-2"}, {"", "amd64", ">3", ""}, {"a", "amd64", "3", ""}, {"b", "arm64", "3", ""}, {"absent", "amd64", "1", ""}, {"", "amd64", "bad", ""},
	} {
		env, err := m.environment(tc.env, json.RawMessage(`{"arch":"`+tc.arch+`"}`), map[string]string{"runtime": tc.rule})
		if env.Image != tc.image || (err != nil) != (tc.image == "") {
			t.Errorf("%+v => %v %v", tc, env, err)
		}
	}
}

func TestNativeCacheKeys(t *testing.T) {
	var first string
	for _, version := range []string{"1", "2", ""} {
		caches := []model.Cache{{Key: "{{native.sdk}}"}, {Key: "fixed"}}
		native := map[string]string{}
		if version != "" {
			native["sdk"] = version
		}
		err := resolveCacheKeys(caches, native)
		if version == "" {
			if err == nil {
				t.Fatal("accepted missing sdk")
			}
			continue
		}
		if err != nil || caches[0].Key == first || caches[0].Key != model.Key("sdk", version) || caches[1].Key != "fixed" {
			t.Fatal(caches, err)
		}
		first = caches[0].Key
	}
}
