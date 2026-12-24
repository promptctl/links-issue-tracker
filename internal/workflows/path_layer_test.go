package workflows

import (
	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/promptctl/links-issue-tracker/internal/templates"
)

// pathEnv is the test environment with LIT_WORKFLOW_PATH listing dirs, in
// order. The suite's environment leaves the variable out, so a test that
// wants the path layer sets it on the Env it hands Load.
func pathEnv(dirs ...string) environ.Env {
	return testEnv().With(config.WorkflowPathEnv + "=" + strings.Join(dirs, string(filepath.ListSeparator)))
}

func TestLoadReadsEachWorkflowPathDirectoryAsAPathLayer(t *testing.T) {
	workspaceRoot, _ := isolate(t)
	plugin := t.TempDir()
	writeWorkflow(t, plugin, "review/law-review.md", "---\nid: law-review\nstates: [review]\n---\nrun the review")
	env := pathEnv(plugin)

	def, ok := findDefinition(Load(env, workspaceRoot), "law-review")
	if !ok {
		t.Fatal("Load() has no law-review, want the definition from the LIT_WORKFLOW_PATH directory")
	}
	if def.Source != templates.SourcePath || def.Root != plugin || def.Path != "review/law-review.md" {
		t.Fatalf("law-review source/root/path = %s/%s/%s, want path/%s/review/law-review.md", def.Source, def.Root, def.Path, plugin)
	}
	if def.Location() != filepath.Join(plugin, "review", "law-review.md") {
		t.Fatalf("Location() = %s, want the file's full path", def.Location())
	}
}

func TestLoadPathLayerSitsBetweenGlobalAndEmbedded(t *testing.T) {
	workspaceRoot, globalWorkflows := isolate(t)
	plugin := t.TempDir()
	writeWorkflow(t, plugin, "shared.md", "---\nid: shared\nevents: [show_ticket]\n---\nfrom the plugin")
	writeWorkflow(t, globalWorkflows, "shared.md", "---\nid: shared\nevents: [show_ticket]\n---\nfrom global")
	writeWorkflow(t, plugin, "done.md", "---\nid: done\nevents: [work_finished]\n---\nfrom the plugin")
	env := pathEnv(plugin)

	set := Load(env, workspaceRoot)
	if def, _ := findDefinition(set, "shared"); def.Source != templates.SourceGlobal {
		t.Fatalf("shared resolved from %s, want global over the path layer", def.Source)
	}
	if def, _ := findDefinition(set, "done"); def.Source != templates.SourcePath {
		t.Fatalf("done resolved from %s, want the path layer over embedded", def.Source)
	}
}

func TestLoadEarlierWorkflowPathEntryWins(t *testing.T) {
	workspaceRoot, _ := isolate(t)
	first, second := t.TempDir(), t.TempDir()
	writeWorkflow(t, first, "x.md", "---\nid: x\nevents: [show_ticket]\n---\nfirst")
	writeWorkflow(t, second, "x.md", "---\nid: x\nevents: [show_ticket]\n---\nsecond")
	env := pathEnv(first, second)

	if def, _ := findDefinition(Load(env, workspaceRoot), "x"); def.Root != first {
		t.Fatalf("x resolved from %s, want the earlier entry %s", def.Root, first)
	}
}

func TestLoadReadsARepeatedWorkflowPathEntryOnce(t *testing.T) {
	workspaceRoot, _ := isolate(t)
	plugin := t.TempDir()
	writeWorkflow(t, plugin, "x.md", "---\nid: x\nevents: [show_ticket]\n---\nbody")
	writeWorkflow(t, plugin, "y.md", "---\nid: x\nevents: [show_ticket]\n---\nduplicate within the layer")
	env := pathEnv(plugin, "", plugin)

	var duplicates int
	for _, w := range Load(env, workspaceRoot).Warnings {
		if strings.Contains(w.Message, "duplicate id") {
			duplicates++
		}
	}
	if duplicates != 1 {
		t.Fatalf("got %d duplicate-id warnings, want 1: the repeated entry must be read once", duplicates)
	}
}

func TestLoadWarnsAndSkipsAnUnusableWorkflowPathEntry(t *testing.T) {
	workspaceRoot, _ := isolate(t)
	file := filepath.Join(t.TempDir(), "file.md")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "gone")
	env := pathEnv("relative/dir", missing, file)

	set := Load(env, workspaceRoot)
	if len(authored(set)) != 0 {
		t.Fatalf("authored definitions = %v, want none from unusable entries", authored(set))
	}
	for _, entry := range []string{"relative/dir", missing, file} {
		found := false
		for _, w := range set.Warnings {
			if w.Source == templates.SourcePath && w.Location() == entry && strings.Contains(w.Message, config.WorkflowPathEnv) {
				found = true
			}
		}
		if !found {
			t.Errorf("no path-layer warning for %s in %v", entry, set.Warnings)
		}
	}
}

func TestRegistrationLineAppendsWhenSourcedByAShell(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	first := t.TempDir()
	second := filepath.Join(t.TempDir(), "it's a dir")
	if err := os.Mkdir(second, 0o755); err != nil {
		t.Fatal(err)
	}
	var script []string
	for _, dir := range []string{first, second, first} {
		line, err := RegistrationLine(dir)
		if err != nil {
			t.Fatalf("RegistrationLine(%s) error = %v", dir, err)
		}
		script = append(script, line)
	}
	script = append(script, `printf %s "$`+config.WorkflowPathEnv+`"`)
	cmd := exec.Command("bash", "-c", strings.Join(script, "\n"))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bash error = %v", err)
	}
	roots, warnings := workflowPathRoots(pathEnv(string(out)))
	if len(warnings) != 0 || len(roots) != 2 || roots[0] != first || roots[1] != second {
		t.Fatalf("roots = %q, warnings = %v; want [%s %s] from %q", roots, warnings, first, second, out)
	}
}

func TestRegistrationLineRefusesAnUnusableDirectory(t *testing.T) {
	for _, dir := range []string{"relative", filepath.Join(t.TempDir(), "gone")} {
		if _, err := RegistrationLine(dir); err == nil {
			t.Errorf("RegistrationLine(%s) error = nil, want a refusal", dir)
		}
	}
}
