package review

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

var (
	gemLine      = regexp.MustCompile(`^\s*gem\s+["']([^"']+)["']`)
	pythonName   = regexp.MustCompile(`^\s*([A-Za-z0-9][A-Za-z0-9._-]*)`)
	pythonSepRun = regexp.MustCompile(`[-_.]+`)
)

func Manifest(file string) bool {
	return manifestNames(fold(path.Base(file))) != nil
}

func NewDependencies(file string, before, after []byte) []string {
	names := manifestNames(fold(path.Base(file)))
	if names == nil {
		return nil
	}

	was, err := names(before)
	if err != nil {
		return nil
	}

	now, err := names(after)
	if err != nil {
		return nil
	}

	var added []string
	for _, n := range now {
		if !slices.Contains(was, n) && !slices.Contains(added, n) {
			added = append(added, n)
		}
	}

	slices.Sort(added)

	return added
}

func ScriptsChanged(file string, before, after []byte) bool {
	var keys []string
	switch fold(path.Base(file)) {
	case "package.json":
		keys = []string{"scripts", "bin"}
	case "composer.json":
		keys = []string{"scripts"}
	default:
		return false
	}

	was, err := jsonObject(before)
	if err != nil {
		return !bytes.Equal(before, after)
	}

	now, err := jsonObject(after)
	if err != nil {
		return !bytes.Equal(before, after)
	}

	return slices.ContainsFunc(keys, func(k string) bool { return !reflect.DeepEqual(was[k], now[k]) })
}

func SourceChanges(file string, before, after []byte) []string {
	base := fold(path.Base(file))
	if ok, _ := path.Match("requirements*.txt", base); ok {
		return requirementsOptions(before, after)
	}

	var sources func(before, after []byte) ([]string, error)
	switch base {
	case "go.mod":
		sources = goModReplaces
	case "package.json":
		sources = packageSources
	case "cargo.toml":
		sources = cargoSources
	default:
		return nil
	}

	found, err := sources(before, after)
	if err != nil {
		return nil
	}

	slices.Sort(found)

	return slices.Compact(found)
}

func goModReplaces(before, after []byte) ([]string, error) {
	was, err := modfile.Parse("go.mod", before, nil)
	if err != nil {
		return nil, err
	}

	now, err := modfile.Parse("go.mod", after, nil)
	if err != nil {
		return nil, err
	}

	var found []string
	for _, r := range now.Replace {
		if !slices.ContainsFunc(was.Replace, func(w *modfile.Replace) bool { return w.Old == r.Old && w.New == r.New }) {
			found = append(found, fmt.Sprintf("replace %s => %s", modString(r.Old), modString(r.New)))
		}
	}

	return found, nil
}

func modString(m module.Version) string {
	if m.Version == "" {
		return m.Path
	}

	return m.Path + " " + m.Version
}

func packageSources(before, after []byte) ([]string, error) {
	was, err := jsonObject(before)
	if err != nil {
		return nil, err
	}

	now, err := jsonObject(after)
	if err != nil {
		return nil, err
	}

	var found []string
	for _, section := range []string{"dependencies", "devDependencies", "peerDependencies", "optionalDependencies"} {
		old, _ := was[section].(map[string]any)
		deps, _ := now[section].(map[string]any)
		for name, v := range deps {
			spec, _ := v.(string)
			if spec != "" && spec != old[name] && remoteSpec(spec) {
				found = append(found, name+": "+spec)
			}
		}
	}

	return found, nil
}

func remoteSpec(spec string) bool {
	prefixes := []string{"http:", "https:", "git", "github:", "file:", "link:"}
	return strings.Contains(spec, "://") ||
		slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(strings.ToLower(spec), p) })
}

func requirementsOptions(before, after []byte) []string {
	was := map[string]bool{}
	for line := range strings.Lines(string(before)) {
		was[strings.TrimSpace(line)] = true
	}

	var found []string
	for line := range strings.Lines(string(after)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "-") && !was[line] {
			found = append(found, line)
		}
	}

	slices.Sort(found)

	return slices.Compact(found)
}

func cargoSources(before, after []byte) ([]string, error) {
	var was, now map[string]any
	if _, err := toml.Decode(string(before), &was); err != nil {
		return nil, err
	}

	if _, err := toml.Decode(string(after), &now); err != nil {
		return nil, err
	}

	var found []string

	oldPatch, _ := was["patch"].(map[string]any)
	patch, _ := now["patch"].(map[string]any)
	for registry, crates := range patch {
		old, _ := oldPatch[registry].(map[string]any)
		cm, _ := crates.(map[string]any)
		for name, v := range cm {
			if !reflect.DeepEqual(old[name], v) {
				found = append(found, fmt.Sprintf("patch.%s %s", registry, name))
			}
		}
	}

	oldDeps, deps := cargoTables(was), cargoTables(now)
	for key, v := range deps {
		spec, _ := v.(map[string]any)
		if reflect.DeepEqual(oldDeps[key], v) {
			continue
		}

		for _, field := range []string{"git", "path"} {
			if s, ok := spec[field].(string); ok {
				found = append(found, fmt.Sprintf("%s: %s %s", key, field, s))
			}
		}
	}

	return found, nil
}

func cargoTables(doc map[string]any) map[string]any {
	sections := []string{"dependencies", "dev-dependencies", "build-dependencies"}

	deps := map[string]any{}
	add := func(table map[string]any) {
		for _, s := range sections {
			m, _ := table[s].(map[string]any)
			for name, v := range m {
				deps[name] = v
			}
		}
	}

	add(doc)

	targets, _ := doc["target"].(map[string]any)
	for _, t := range targets {
		tm, _ := t.(map[string]any)
		add(tm)
	}

	return deps
}

func manifestNames(base string) func([]byte) ([]string, error) {
	if ok, _ := path.Match("requirements*.txt", base); ok {
		return requirementsNames
	}

	switch base {
	case "go.mod":
		return goModNames
	case "package.json":
		return jsonKeys("dependencies", "devDependencies", "peerDependencies", "optionalDependencies")
	case "composer.json":
		return jsonKeys("require", "require-dev")
	case "cargo.toml":
		return cargoNames
	case "pyproject.toml":
		return pyprojectNames
	case "gemfile":
		return gemfileNames
	}

	return nil
}

func goModNames(data []byte) ([]string, error) {
	f, err := modfile.ParseLax("go.mod", data, nil)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(f.Require))
	for _, r := range f.Require {
		names = append(names, r.Mod.Path)
	}

	return names, nil
}

func jsonKeys(sections ...string) func([]byte) ([]string, error) {
	return func(data []byte) ([]string, error) {
		obj, err := jsonObject(data)
		if err != nil {
			return nil, err
		}

		var names []string
		for _, s := range sections {
			names = append(names, mapKeys(obj[s])...)
		}

		return names, nil
	}
}

func jsonObject(data []byte) (map[string]any, error) {
	obj := map[string]any{}
	if len(bytes.TrimSpace(data)) == 0 {
		return obj, nil
	}

	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, err
	}

	return obj, nil
}

func cargoNames(data []byte) ([]string, error) {
	var doc map[string]any
	if _, err := toml.Decode(string(data), &doc); err != nil {
		return nil, err
	}

	sections := []string{"dependencies", "dev-dependencies", "build-dependencies"}

	var names []string
	for _, s := range sections {
		names = append(names, mapKeys(doc[s])...)
	}

	targets, _ := doc["target"].(map[string]any)
	for _, t := range targets {
		tm, _ := t.(map[string]any)
		for _, s := range sections {
			names = append(names, mapKeys(tm[s])...)
		}
	}

	return names, nil
}

func pyprojectNames(data []byte) ([]string, error) {
	var doc struct {
		Project struct {
			Dependencies         []string            `toml:"dependencies"`
			OptionalDependencies map[string][]string `toml:"optional-dependencies"`
		} `toml:"project"`
		Tool struct {
			Poetry map[string]any `toml:"poetry"`
		} `toml:"tool"`
	}
	if _, err := toml.Decode(string(data), &doc); err != nil {
		return nil, err
	}

	specs := doc.Project.Dependencies
	for _, group := range doc.Project.OptionalDependencies {
		specs = append(specs, group...)
	}

	var names []string
	for _, s := range specs {
		if m := pythonName.FindStringSubmatch(s); m != nil {
			names = append(names, normalizePython(m[1]))
		}
	}

	poetry := []any{doc.Tool.Poetry["dependencies"], doc.Tool.Poetry["dev-dependencies"]}
	groups, _ := doc.Tool.Poetry["group"].(map[string]any)
	for _, g := range groups {
		gm, _ := g.(map[string]any)
		poetry = append(poetry, gm["dependencies"])
	}

	for _, deps := range poetry {
		for _, k := range mapKeys(deps) {
			if k != "python" {
				names = append(names, normalizePython(k))
			}
		}
	}

	return names, nil
}

func requirementsNames(data []byte) ([]string, error) {
	var names []string

	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") {
			continue
		}

		if m := pythonName.FindStringSubmatch(line); m != nil {
			names = append(names, normalizePython(m[1]))
		}
	}

	return names, sc.Err()
}

func gemfileNames(data []byte) ([]string, error) {
	var names []string

	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		if m := gemLine.FindStringSubmatch(sc.Text()); m != nil {
			names = append(names, m[1])
		}
	}

	return names, sc.Err()
}

func normalizePython(name string) string {
	return pythonSepRun.ReplaceAllString(strings.ToLower(name), "-")
}

func mapKeys(v any) []string {
	m, _ := v.(map[string]any)

	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}

	return keys
}
