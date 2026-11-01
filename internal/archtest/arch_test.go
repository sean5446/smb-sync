// Package archtest enforces the import rules from PLAN.md.
//
// These are the boundaries that keep the core reusable: if they erode, the next
// UI cannot be swapped in and the SMB library cannot be replaced. A test is the
// only thing that actually holds them.
package archtest

import (
	"os/exec"
	"strings"
	"testing"
)

const module = "github.com/sean5446/smb-sync"

// imports maps each package in the module to its direct imports.
func imports(t *testing.T) map[string][]string {
	t.Helper()
	out, err := exec.Command("go", "list", "-f", "{{.ImportPath}} {{join .Imports \" \"}}", "./...").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	m := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		m[fields[0]] = fields[1:]
	}
	return m
}

func TestCoreImportsOnlyStdlib(t *testing.T) {
	for _, imp := range imports(t)[module+"/internal/core"] {
		if strings.Contains(imp, ".") && !strings.HasPrefix(imp, module) {
			t.Errorf("core must import only the standard library, found %q", imp)
		}
		if strings.HasPrefix(imp, module) {
			t.Errorf("core must not import other packages in this module, found %q", imp)
		}
	}
}

// Nothing outside internal/smb may name the SMB library. Upstream went
// unmaintained once already; the fork must stay replaceable.
func TestOnlyInternalSMBImportsTheSMBLibrary(t *testing.T) {
	const lib = "github.com/cloudsoda/go-smb2"
	for pkg, imps := range imports(t) {
		for _, imp := range imps {
			if imp != lib {
				continue
			}
			if pkg != module+"/internal/smb" {
				t.Errorf("%s imports %s; it must go through internal/smb", pkg, lib)
			}
		}
	}
}

// Adapters depend on app, never the reverse.
func TestAppAndCoreDoNotImportAdapters(t *testing.T) {
	all := imports(t)
	for _, pkg := range []string{
		module + "/internal/app",
		module + "/internal/core",
		module + "/internal/scan",
		module + "/internal/diff",
		module + "/internal/match",
	} {
		for _, imp := range all[pkg] {
			if strings.Contains(imp, "/internal/adapter/") {
				t.Errorf("%s imports adapter package %s", pkg, imp)
			}
		}
	}
}

// The core and CLI must build and test with no GUI and no frontend toolchain,
// which is what keeps syncing possible when a UI breaks.
func TestNoUIDependencies(t *testing.T) {
	banned := []string{"wails", "webview", "fyne", "gtk"}
	for pkg, imps := range imports(t) {
		for _, imp := range imps {
			for _, b := range banned {
				if strings.Contains(strings.ToLower(imp), b) {
					t.Errorf("%s imports %s, which couples the core to a UI toolkit", pkg, imp)
				}
			}
		}
	}
}
