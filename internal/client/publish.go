package client

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"offload.dev/offload/internal/extensions"
	"offload.dev/offload/internal/model"
	"offload.dev/offload/internal/ui"
)

const catalogRepo = "AgentKosticka/offload-index"

func command(dir string, input []byte, tool string, args ...string) (string, error) {
	c := exec.Command(tool, args...)
	c.Dir = dir
	c.Stdin = bytes.NewReader(input)
	b, e := c.Output()
	if e != nil {
		if ex, ok := e.(*exec.ExitError); ok {
			return "", fmt.Errorf("%s %s: %s (%w)", tool, args[0], strings.TrimSpace(string(ex.Stderr)), e)
		}
		return "", e
	}
	return strings.TrimSpace(string(b)), nil
}

func (o *options) publish(dir string) error {
	o.ui.Start("Checking extension and fixtures", 0)
	p, e := extensions.Directory(dir, false)
	if e != nil {
		return e
	}
	meta := p.Metadata
	if meta.Name == "" || meta.License == "" || meta.Description == "" || len(p.Files["README.md"]) == 0 {
		return fmt.Errorf("provide metadata name, license, description and README.md")
	}
	if o.submit && !regexp.MustCompile("^[a-z0-9][a-z0-9-]*$").MatchString(filepath.Base(meta.ID)) {
		return fmt.Errorf("catalog names must be lowercase with digits or hyphens")
	}
	fixtures, _ := filepath.Glob(filepath.Join(dir, "fixtures", "*"))
	if len(fixtures) == 0 {
		return fmt.Errorf("provide a detection and planning fixture under fixtures/")
	}
	for _, d := range fixtures {
		if e = testFixture(p, d, false); e != nil {
			return e
		}
	}
	archive, e := extensions.Pack(p)
	if e != nil {
		return e
	}
	tag := "v" + meta.Version
	o.ui.Stop()
	msg := fmt.Sprintf("Validated %s %s (%s, SHA256 %s)", meta.ID, tag, ui.ByteSize(int64(len(archive))), model.Hash(archive))
	if o.ui.Rich {
		o.ui.Success(msg)
	} else {
		fmt.Fprintln(os.Stderr, msg)
	}
	if o.dryRun {
		const dry = "Dry run complete. No signing key, GitHub release or catalog submission created."
		if o.ui.Rich {
			o.ui.Notice(dry)
		} else {
			fmt.Fprintln(os.Stderr, dry)
		}
		return nil
	}
	if _, e = exec.LookPath("gh"); e != nil {
		return fmt.Errorf("install GitHub CLI and run gh auth login")
	}
	o.ui.Start("Checking release and repository", 0)
	git := func(args ...string) (string, error) { return command(dir, nil, "git", args...) }
	gh := func(args ...string) (string, error) { return command(dir, nil, "gh", args...) }
	dirty, e := git("status", "--porcelain")
	if e != nil {
		return e
	}
	if dirty != "" {
		return fmt.Errorf("commit and push your changes before publishing:\n%s", dirty)
	}
	head, e := git("rev-parse", "HEAD")
	if e != nil {
		return e
	}
	repo, e := gh("repo", "view", "--json", "nameWithOwner,isPrivate", "--jq", `select(.isPrivate==false) | .nameWithOwner`)
	if e != nil {
		return e
	}
	if !regexp.MustCompile("^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$").MatchString(repo) {
		return fmt.Errorf("publish from a public GitHub repository with a configured remote")
	}
	if _, e = gh("api", "repos/"+repo+"/commits/"+head, "--jq", ".sha"); e != nil {
		return fmt.Errorf("push the commit to %s before publishing: %w", repo, e)
	}
	if ref, err := gh("api", "repos/"+repo+"/commits/"+tag, "--jq", ".sha"); err == nil && ref != head {
		return fmt.Errorf("%s already points to a different commit", tag)
	}
	action := "Publish a signed GitHub release"
	if o.submit {
		action += " and open a catalog pull request"
	}
	if !o.approve(fmt.Sprintf("%s for %s at %s (%s)?", action, repo, head[:12], tag)) {
		return fmt.Errorf("declined")
	}
	o.ui.Start("Publishing "+tag, 0)
	tmp, e := os.MkdirTemp("", "offload-release-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(tmp)
	item, e := o.store().Bundle(p, archive, repo, tmp)
	if e != nil {
		return e
	}
	if o.submit {
		if _, e = mergeEntryFromRemote(item); e != nil {
			return e
		}
	}
	if _, err := gh("release", "view", tag, "-R", repo); err == nil {
		// A retry can finish an interrupted submission but cannot overwrite a release.
		other := filepath.Join(tmp, "published")
		if _, e = gh("release", "download", tag, "-R", repo, "--dir", other, "--pattern", "extension.offload", "--pattern", "publisher.pub", "--pattern", "extension.offload.sig"); e != nil {
			return e
		}
		for _, f := range []string{"extension.offload", "publisher.pub", "extension.offload.sig"} {
			b, err := os.ReadFile(filepath.Join(other, f))
			if err != nil {
				return err
			}
			want, err := os.ReadFile(filepath.Join(tmp, f))
			if err != nil || !bytes.Equal(b, want) {
				return fmt.Errorf("published %s differs, bump the version", f)
			}
		}
	} else {
		args := []string{"release", "create", tag, "-R", repo, "--target", head, "--title", meta.Name + " " + tag, "--notes", meta.Description + "\n\nInstall with `offload extension install github:" + repo + "`."}
		if semver.MustParse(meta.Version).Prerelease() != "" {
			args = append(args, "--prerelease")
		}
		for _, n := range []string{"extension.offload", "extension.offload.sig", "publisher.pub"} {
			args = append(args, filepath.Join(tmp, n))
		}
		if _, e = gh(args...); e != nil {
			return e
		}
	}
	o.ui.Stop()
	o.ui.Success("Release available  " + tag)
	fmt.Printf("https://github.com/%s/releases/tag/%s\nInstall with offload extension install github:%s\n", repo, tag, repo)
	if o.submit {
		if e = submitCatalog(item); e != nil {
			return fmt.Errorf("release is available. Retry publish --submit after resolving catalog error: %w", e)
		}
	}
	return nil
}

func ghAPI(endpoint string, body any, method string, dst any) error {
	args := []string{"api", endpoint}
	var input []byte
	if body != nil {
		input = model.JSON(body)
		args = append(args, "--method", method, "--input", "-")
	}
	out, e := command("", input, "gh", args...)
	if e != nil {
		return e
	}
	if dst != nil {
		return json.Unmarshal([]byte(out), dst)
	}
	return nil
}

type catalogChange struct {
	base, sha string
	data      []byte
}

func mergeEntryFromRemote(item extensions.Release) (catalogChange, error) {
	var c catalogChange
	var ref struct{ SHA string }
	if e := ghAPI("repos/"+catalogRepo+"/commits/main", nil, "", &ref); e != nil {
		return c, e
	}
	c.base = ref.SHA
	var file struct{ SHA, Content string }
	if e := ghAPI("repos/"+catalogRepo+"/contents/index.json?ref="+c.base, nil, "", &file); e != nil {
		return c, e
	}
	c.sha = file.SHA
	b, e := base64.StdEncoding.DecodeString(file.Content)
	if e != nil {
		return c, e
	}
	c.data, e = mergeEntry(b, item)
	return c, e
}
func mergeEntry(b []byte, item extensions.Release) ([]byte, error) {
	var rows []json.RawMessage
	if e := json.Unmarshal(b, &rows); e != nil {
		return nil, e
	}
	for _, raw := range rows {
		var old extensions.Release
		if e := json.Unmarshal(raw, &old); e != nil {
			return nil, e
		}
		if old.Name != item.Name {
			continue
		}
		if old.ID != item.ID || old.Key != item.Key {
			return nil, fmt.Errorf("catalog name %s is already assigned to a different publisher or key", item.Name)
		}
		if old.Repository != item.Repository {
			return nil, fmt.Errorf("catalog name %s is already assigned to a different repository", item.Name)
		}
		if old.Version == item.Version {
			if old.SHA256 != item.SHA256 || old.URL != item.URL {
				return nil, fmt.Errorf("this catalog version already exists, bump the version")
			}
			return nil, nil
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if e := enc.Encode(item); e != nil {
		return nil, e
	}
	rows = append(rows, bytes.Clone(buf.Bytes()))
	buf.Reset()
	enc.SetIndent("", "  ")
	if e := enc.Encode(rows); e != nil {
		return nil, e
	}
	return buf.Bytes(), nil
}
func submitCatalog(item extensions.Release) error {
	c, e := mergeEntryFromRemote(item)
	if e != nil {
		return e
	}
	if c.data == nil {
		fmt.Println("Catalog already contains this version.")
		return nil
	}
	var user struct{ Login string }
	if e = ghAPI("user", nil, "", &user); e != nil {
		return e
	}
	branch := "offload/" + item.Name + "-" + item.Version + "-" + item.SHA256[:8]
	title := "feat: add " + item.ID + " " + item.Version
	var prs []struct {
		URL string `json:"html_url"`
	}
	if e = ghAPI("repos/"+catalogRepo+"/pulls?state=open&head="+user.Login+":"+branch, nil, "", &prs); e != nil {
		return e
	}
	if len(prs) > 0 {
		fmt.Println(prs[0].URL)
		return nil
	}
	repo := catalogRepo
	if !strings.EqualFold(user.Login, strings.Split(catalogRepo, "/")[0]) {
		var fork struct {
			FullName string `json:"full_name"`
		}
		if e = ghAPI("repos/"+catalogRepo+"/forks", map[string]any{"default_branch_only": true}, "POST", &fork); e != nil {
			return e
		}
		repo = fork.FullName
		if !strings.HasPrefix(strings.ToLower(repo), strings.ToLower(user.Login)+"/") {
			return fmt.Errorf("unexpected fork owner")
		}
		for i := 0; i < 12; i++ {
			if ghAPI("repos/"+repo+"/commits/"+c.base, nil, "", nil) == nil {
				break
			}
			time.Sleep(2 * time.Second)
		}
	}
	endpoint := "repos/" + repo
	if e = ghAPI(endpoint+"/git/refs", map[string]string{"ref": "refs/heads/" + branch, "sha": c.base}, "POST", nil); e != nil {
		var prev struct{ Content, SHA string }
		if err := ghAPI(endpoint+"/contents/index.json?ref="+branch, nil, "", &prev); err != nil {
			return e
		}
		b, err := base64.StdEncoding.DecodeString(prev.Content)
		if err != nil || !bytes.Equal(b, c.data) && prev.SHA != c.sha {
			return e
		}
		if bytes.Equal(b, c.data) {
			c.data = nil
		}
	}
	if c.data != nil {
		req := map[string]string{"branch": branch, "message": title, "sha": c.sha, "content": base64.StdEncoding.EncodeToString(c.data)}
		if e = ghAPI(endpoint+"/contents/index.json", req, "PUT", nil); e != nil {
			return e
		}
	}
	var pr struct {
		URL string `json:"html_url"`
	}
	req := map[string]string{"base": "main", "head": user.Login + ":" + branch, "title": title, "body": "Package: " + item.URL + "\n\nSHA-256: " + item.SHA256 + "\n\nPlease verify the publisher and permissions before signing the catalog."}
	if e = ghAPI("repos/"+catalogRepo+"/pulls", req, "POST", &pr); e != nil {
		return e
	}
	fmt.Println(pr.URL)
	return nil
}
