package generator

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func readNextJsTemplate(t *testing.T, name string) string {
	t.Helper()
	b, err := nextJsAppProject.ReadFile("NextJsApp/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The Next.js template names its Node version in three places; Dependabot only
// updates one of them (npm: @types/node), so this keeps them in step.
func TestNextJsTemplateNodeVersionInSync(t *testing.T) {
	read := func(name string) string { return readNextJsTemplate(t, name) }

	nvmrc := strings.TrimSpace(read(".nvmrc"))

	docker := regexp.MustCompile(`(?m)^FROM node:([0-9.]+)-`).FindStringSubmatch(read("Dockerfile"))
	if docker == nil {
		t.Fatal("Dockerfile: no 'FROM node:<version>-' line")
	}
	if docker[1] != nvmrc {
		t.Errorf("Node versions differ: .nvmrc %s, Dockerfile %s", nvmrc, docker[1])
	}

	var pkg struct {
		DevDependencies map[string]string `json:"devDependencies"`
		Dependencies    map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal([]byte(read("package.json")), &pkg); err != nil {
		t.Fatal(err)
	}
	types := pkg.DevDependencies["@types/node"]
	if types == "" {
		types = pkg.Dependencies["@types/node"]
	}
	major := strings.SplitN(nvmrc, ".", 2)[0]
	if got := strings.SplitN(strings.TrimLeft(types, "^~>= "), ".", 2)[0]; got != major {
		t.Errorf("@types/node %q doesn't match Node %s (major %s)", types, nvmrc, major)
	}
}

// The image installs pnpm itself (Node 25+ has no corepack), so its version is
// in the Dockerfile and in package.json.
func TestNextJsTemplatePnpmVersionInSync(t *testing.T) {
	var pkg struct {
		PackageManager string `json:"packageManager"`
	}
	if err := json.Unmarshal([]byte(readNextJsTemplate(t, "package.json")), &pkg); err != nil {
		t.Fatal(err)
	}
	if install := "npm install -g " + pkg.PackageManager + " "; pkg.PackageManager == "" || !strings.Contains(readNextJsTemplate(t, "Dockerfile"), install) {
		t.Errorf("pnpm versions differ: package.json has packageManager %q, the Dockerfile doesn't run %q", pkg.PackageManager, install)
	}
}
