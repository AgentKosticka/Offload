package extensions

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"offload.dev/offload/internal/model"
	"os"
	"path/filepath"
	"strings"
)

// Release contains only public distribution metadata. Signing material is never
// copied into the checkout or published through the release API.
type Release struct {
	Entry
	Publisher string
	Core      string
}

func (s Store) Bundle(p Package, archive []byte, repo, out string) (Release, error) {
	var item Release
	if err := os.MkdirAll(s.Dir, 0700); err != nil {
		return item, err
	}
	key := filepath.Join(s.Dir, "publisher.key")
	if st, err := os.Lstat(key); os.IsNotExist(err) {
		if err = Keygen(key); err != nil {
			return item, err
		}
		fmt.Fprintln(os.Stderr, "Generated a signing key. Keep a private backup of", key)
	} else if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return item, fmt.Errorf("require private regular signing key %s (chmod 600)", key)
	}
	raw, e := os.ReadFile(key)
	if e != nil {
		return item, e
	}
	priv, e := hex.DecodeString(strings.TrimSpace(string(raw)))
	if e != nil || len(priv) != ed25519.PrivateKeySize {
		return item, fmt.Errorf("invalid publisher key")
	}
	pub := hex.EncodeToString(ed25519.NewKeyFromSeed(priv[:ed25519.SeedSize])[ed25519.SeedSize:])
	signature := hex.EncodeToString(ed25519.Sign(priv, archive))
	if !verify(pub, signature, archive) {
		return item, fmt.Errorf("publisher key pair is inconsistent")
	}
	for name, b := range map[string][]byte{"extension.offload": archive, "publisher.pub": []byte(pub), "extension.offload.sig": []byte(signature)} {
		if err := os.WriteFile(filepath.Join(out, name), b, 0600); err != nil {
			return item, err
		}
	}
	m := p.Metadata
	id := strings.Split(m.ID, "/")
	item = Release{Entry: Entry{Name: id[1], ID: m.ID, Version: m.Version, Description: m.Description,
		SHA256: model.Hash(archive), Key: pub, Signature: signature,
		URL: fmt.Sprintf("https://github.com/%s/releases/download/v%s/extension.offload", repo, m.Version), Repository: repo},
		Publisher: id[0], Core: p.Compatibility.Core}
	return item, nil
}
