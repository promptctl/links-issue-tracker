package workflows

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/promptctl/links-issue-tracker/internal/config"
	"github.com/promptctl/links-issue-tracker/internal/environ"
	"github.com/promptctl/links-issue-tracker/internal/pathspec"
	"github.com/promptctl/links-issue-tracker/internal/templates"
)

//go:embed defaults/*.md
var embeddedDefaultsRaw embed.FS

// embeddedDefaultsFS roots the embedded tree at "defaults" so its entries walk
// with the same root-relative paths as the project and global layers below.
var embeddedDefaultsFS = mustSub(embeddedDefaultsRaw, "defaults")

func mustSub(fsys embed.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		// The go:embed directive above guarantees "defaults" exists; a
		// failure here is a compile-time impossibility, not a state to
		// recover from at runtime.
		panic("workflows: embedded defaults subtree missing: " + err.Error())
	}
	return sub
}

// layer is one root Load reads definitions from. root is the directory fsys
// reads, empty for the embedded layer; a nil fsys is an absent layer.
type layer struct {
	fsys   fs.FS
	root   string
	source templates.Source
}

// Load discovers every workflow definition visible to the workspace and
// resolves them into one Set: project layer first, then global, then each
// directory LIT_WORKFLOW_PATH names in its listed order, then the embedded
// defaults shipped with this binary — merged by ID with the nearer layer
// winning. The project and global layers outrank the path layer so a user can
// override or switch off any definition a plugin ships.
//
// Load cannot fail: an absent project or global layer contributes nothing,
// and every per-file problem — unreadable entry, malformed frontmatter, inert
// or unknown-event definitions — is returned as a Warning instead of an
// error, because a broken workflow file must never break a lit invocation. A
// LIT_WORKFLOW_PATH entry that is not an absolute directory is a warning too:
// it was named on purpose, so its absence is news.
func Load(env environ.Env, workspaceRoot string) Set {
	pathRoots, warnings := workflowPathRoots(env)
	layers := []layer{
		dirLayer(projectWorkflowsDir(workspaceRoot), templates.SourceProject),
		dirLayer(globalWorkflowsDir(env), templates.SourceGlobal),
	}
	for _, root := range pathRoots {
		layers = append(layers, layer{os.DirFS(root), root, templates.SourcePath})
	}
	layers = append(layers, layer{embeddedDefaultsFS, "", templates.SourceEmbedded})

	var (
		definitions []Definition
		claimed     = map[string]bool{}
	)
	for _, l := range layers {
		if l.fsys == nil {
			continue
		}
		layerDefs, layerWarns := loadLayer(l.fsys, l.root, l.source)
		warnings = append(warnings, layerWarns...)
		for _, def := range layerDefs {
			// Same ID at a farther layer is the override feature, not a
			// collision: the nearer definition already claimed it.
			if claimed[def.ID] {
				continue
			}
			claimed[def.ID] = true
			definitions = append(definitions, def)
		}
	}
	sort.Slice(definitions, func(i, j int) bool { return definitions[i].ID < definitions[j].ID })
	return Set{Definitions: definitions, Warnings: warnings}
}

// dirLayer adapts a possibly-absent filesystem layer root to a layer, so
// Load's loop treats every layer — real directory or embedded — uniformly. An
// empty root yields a nil fsys, which Load skips.
func dirLayer(dir pathspec.PathSpec, source templates.Source) layer {
	l := layer{root: dir.String(), source: source}
	if !dir.IsEmpty() {
		l.fsys = os.DirFS(dir.String())
	}
	return l
}

// workflowPathRoots reads LIT_WORKFLOW_PATH into the directories it names, in
// order, each once. Empty entries are skipped as PATH's are; a repeated entry
// is kept at its first position, since a SessionStart hook that runs again on
// resume or compaction registers the same directory again.
func workflowPathRoots(env environ.Env) ([]string, []Warning) {
	value, _ := env.Lookup(config.WorkflowPathEnv)
	var (
		roots    []string
		warnings []Warning
		seen     = map[string]bool{}
	)
	for _, entry := range filepath.SplitList(value) {
		if entry == "" || seen[entry] {
			continue
		}
		seen[entry] = true
		if problem := WorkflowRootProblem(entry); problem != "" {
			warnings = append(warnings, Warning{Source: templates.SourcePath, Root: entry, Message: fmt.Sprintf("%s entry skipped: %s", config.WorkflowPathEnv, problem)})
			continue
		}
		roots = append(roots, entry)
	}
	return roots, warnings
}

// WorkflowRootProblem says why dir cannot be a path-layer root, or "" when it
// can: the one rule both reading LIT_WORKFLOW_PATH and registering into it
// apply. [LAW:one-source-of-truth]
func WorkflowRootProblem(dir string) string {
	if !filepath.IsAbs(dir) {
		return "not an absolute path"
	}
	if strings.ContainsRune(dir, filepath.ListSeparator) {
		return fmt.Sprintf("contains %q, which separates %s entries", filepath.ListSeparator, config.WorkflowPathEnv)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err.Error()
	}
	if !info.IsDir() {
		return "not a directory"
	}
	return ""
}

// loadLayer walks one layer root recursively and parses every *.md file into
// a definition. The hierarchy under the root is arbitrary — only the
// ".md"-ness of a file decides participation; its location only seeds the
// default ID. Within a layer a duplicate ID keeps the first file in walk
// (lexical) order and warns about the rest.
func loadLayer(fsys fs.FS, root string, source templates.Source) ([]Definition, []Warning) {
	definitions, warnings := walkLayer(fsys, source)
	for i := range definitions {
		definitions[i].Root = root
	}
	for i := range warnings {
		warnings[i].Root = root
	}
	return definitions, warnings
}

// walkLayer is loadLayer's walk, before the layer's root is stamped on what
// it found.
func walkLayer(fsys fs.FS, source templates.Source) ([]Definition, []Warning) {
	var (
		definitions []Definition
		warnings    []Warning
		claimedBy   = map[string]string{}
	)
	// The callback always returns nil, so WalkDir cannot return an error.
	_ = fs.WalkDir(fsys, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			// An absent layer root is genuine absence, not failure.
			if errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			warnings = append(warnings, Warning{Source: source, Path: path, Message: "cannot read: " + walkErr.Error()})
			return nil
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		raw, readErr := fs.ReadFile(fsys, path)
		if readErr != nil {
			warnings = append(warnings, Warning{Source: source, Path: path, Message: "cannot read: " + readErr.Error()})
			return nil
		}
		def, parseWarns, ok := parseDefinition(string(raw), path, source)
		warnings = append(warnings, parseWarns...)
		if !ok {
			return nil
		}
		if prior, dup := claimedBy[def.ID]; dup {
			warnings = append(warnings, Warning{Source: source, Path: path, Message: fmt.Sprintf("duplicate id %q (already defined by %s): file ignored", def.ID, prior)})
			return nil
		}
		claimedBy[def.ID] = path
		definitions = append(definitions, def)
		return nil
	})
	return definitions, warnings
}

func projectWorkflowsDir(workspaceRoot string) pathspec.PathSpec {
	return pathspec.New(workspaceRoot).Join(".lit", "workflows")
}

func globalWorkflowsDir(env environ.Env) pathspec.PathSpec {
	// [LAW:one-source-of-truth] Global workflow storage reuses config.ConfigDir
	// as the canonical root, beside the templates directory.
	return pathspec.New(config.ConfigDir(env)).Join("workflows")
}
