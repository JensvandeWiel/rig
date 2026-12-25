package core

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// InitResult says what [App.Init] wrote.
type InitResult struct {
	Written []string `json:"written"`
}

// Init adopts the project around dir: it writes rig.toml from what it detects,
// ignores rig.local.toml and locks the toolchain. It keeps an existing
// rig.toml, so running it again finishes an interrupted run.
func (a *App) Init(ctx context.Context, dir string) (InitResult, error) {
	checkout, err := a.deps.Repository.Find(ctx, dir)
	if err != nil {
		return InitResult{}, fmt.Errorf("find the checkout: %w", err)
	}
	var result InitResult
	existing, err := readOptional(filepath.Join(checkout.Root, ConfigFile))
	if err != nil {
		return InitResult{}, err
	}
	if existing == nil {
		if err = a.writeConfig(ctx, checkout.Root); err != nil {
			return InitResult{}, err
		}
		result.Written = append(result.Written, ConfigFile)
	}
	added, err := appendLines(filepath.Join(checkout.Root, _ignoreFile), LocalFile)
	if err != nil {
		return InitResult{}, err
	}
	if added {
		result.Written = append(result.Written, _ignoreFile)
	}
	locked, err := a.Lock(ctx, checkout.Root, false)
	if err != nil {
		return InitResult{}, err
	}
	if locked.Changed {
		result.Written = append(result.Written, LockFile)
	}
	return result, nil
}

func (a *App) writeConfig(ctx context.Context, root string) error {
	framework, err := a.detect(ctx, root)
	if err != nil {
		return err
	}
	_, runtimes, err := a.adapters(framework.Name())
	if err != nil {
		return err
	}
	cfg := Config{
		Schema:    SchemaVersion,
		Name:      projectName(root),
		Framework: framework.Name(),
		Toolchain: map[string]string{},
		Services:  make(map[ServiceKind]Service),
		Sections:  map[string]Section{},
		Env:       Env{Mode: EnvProcess},
		Test:      TestService,
		Worktree:  Worktree{Dir: "../{project}-{slug}", Copy: []string{".env"}},
		Processes: map[string]string{},
		Commands:  map[string]string{},
	}
	var scripts ScriptRunner
	for _, runtime := range runtimes {
		if err = runtime.Configure(ctx, root, &cfg); err != nil {
			return fmt.Errorf("detect the %s settings: %w", runtime.Name(), err)
		}
		if runner, ok := runtime.(ScriptRunner); ok && runtime.Name() == _scriptRunner {
			scripts = runner
		}
	}
	if err = framework.Configure(ctx, root, &cfg, scripts); err != nil {
		return fmt.Errorf("detect the %s settings: %w", framework.Name(), err)
	}
	if err = ValidateConfig(cfg, framework, runtimes); err != nil {
		return fmt.Errorf("check the detected settings: %w", err)
	}
	data, err := a.deps.Codec.EncodeConfig(cfg)
	if err != nil {
		return fmt.Errorf("encode %s: %w", ConfigFile, err)
	}
	return writeFile(filepath.Join(root, ConfigFile), data)
}

func (a *App) detect(ctx context.Context, root string) (Framework, error) {
	for _, framework := range a.deps.Frameworks {
		found, err := framework.Detect(ctx, root)
		if err != nil {
			return nil, fmt.Errorf("detect %s: %w", framework.Name(), err)
		}
		if found {
			return framework, nil
		}
	}
	return nil, &Error{
		Code:    CodeNotProject,
		Message: "no supported framework in " + root,
		Next:    "create the project with its own installer first",
	}
}

// projectName makes a valid project name from the folder name.
func projectName(root string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(filepath.Base(root)) {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
		case b.Len() == 0:
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	if name := strings.TrimSuffix(b.String(), "-"); name != "" {
		return name
	}
	return "app"
}

// appendLines adds the lines that a file does not have yet, creating it if
// needed. It reports whether it wrote anything.
func appendLines(path string, lines ...string) (bool, error) {
	data, err := readOptional(path)
	if err != nil {
		return false, err
	}
	have := splitLines(string(data))
	missing := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return slices.Contains(have, line) })
	if len(missing) == 0 {
		return false, nil
	}
	text := string(data)
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return true, writeFile(path, []byte(text+strings.Join(missing, "\n")+"\n"))
}
