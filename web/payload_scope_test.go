package web

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
)

// ---- Scope: the app client's tests and fixtures stay unchecked ----------

const (
	jstestHarness   = "harness.mjs"
	jstestAppBoot   = "family-app-boot.mjs"
	jstestTypedFile = "typed-fetch.mjs"
	jstestWireFile  = "wire-check.mjs"
	// browserWebRoot is the repo-relative path of the directory the scope
	// scan reads (this package's own), from which imports are resolved.
	browserWebRoot = "web"
)

// browserJSImports reads the relative module specifiers a script imports or
// re-exports, statically or with import(...), and the dynamic imports whose
// path is not a literal. Comments and strings do not count.
func browserJSImports(src string) (specs, unresolved []string) {
	tokens := browserCatchTokens(src)
	literal := func(i int) (string, bool) {
		if i >= len(tokens) || tokens[i].kind != "literal" {
			return "", false
		}
		text := src[tokens[i].start:tokens[i].end]
		return routeQuoted(text)
	}
	for i, tok := range tokens {
		if i > 0 && tokens[i-1].kind == "." {
			continue
		}
		next := i + 1
		switch tok.kind {
		case "import":
			if next >= len(tokens) || tokens[next].kind == "." {
				continue
			}
			if tokens[next].kind == "(" {
				end := catchGroupEnd(tokens, next)
				if end < 0 {
					unresolved = append(unresolved, fmt.Sprintf("import( at offset %d is not closed", tok.start))
					continue
				}
				inner := tokens[next+1 : end]
				if spec, ok := browserTemplateSpec(src, inner); ok {
					specs = append(specs, spec)
				} else if len(inner) >= 1 && len(inner) <= 2 && inner[0].kind == "literal" {
					if spec, ok := literal(next + 1); ok && (len(inner) == 1 || inner[1].kind == ",") {
						specs = append(specs, spec)
						continue
					}
					line, col := browserCatchLocation(src[:tok.start])
					unresolved = append(unresolved, fmt.Sprintf("%d:%d: import(%s) path is not a literal", line, col, src[inner[0].start:inner[len(inner)-1].end]))
				} else {
					line, col := browserCatchLocation(src[:tok.start])
					text := ""
					if len(inner) > 0 {
						text = src[inner[0].start:inner[len(inner)-1].end]
					}
					unresolved = append(unresolved, fmt.Sprintf("%d:%d: import(%s) path is not a literal", line, col, text))
				}
				continue
			}
			if spec, ok := literal(next); ok { // import 'x'
				specs = append(specs, spec)
				continue
			}
			for j := next; j < len(tokens); j++ {
				if tokens[j].kind == "{" {
					j = catchGroupEnd(tokens, j)
					if j < 0 {
						break
					}
				}
				if tokens[j].kind == ";" {
					break
				}
				if tokens[j].kind == "from" {
					if spec, ok := literal(j + 1); ok {
						specs = append(specs, spec)
					}
					break
				}
			}
		case "export":
			j := next
			if j < len(tokens) && tokens[j].kind == "{" {
				j = catchGroupEnd(tokens, j) + 1
			} else if j < len(tokens) && tokens[j].kind == "*" {
				j++
				if j+1 < len(tokens) && tokens[j].kind == "as" {
					j += 2
				}
			} else {
				continue
			}
			if j > 0 && j+1 < len(tokens) && tokens[j].kind == "from" {
				if spec, ok := literal(j + 1); ok {
					specs = append(specs, spec)
				}
			}
		}
	}
	return specs, unresolved
}

// browserTemplateSpec reads a template literal path such as
// `../app/js/app.js?boot=${n}`: the part before ? or # must hold no ${.
func browserTemplateSpec(src string, inner []catchToken) (string, bool) {
	if len(inner) < 2 || src[inner[0].start:inner[0].end] != "`" || src[inner[len(inner)-1].start:inner[len(inner)-1].end] != "`" {
		return "", false
	}
	js := browserRouteSource{src: src, tokens: inner}
	if !js.singleTemplate(inner) {
		return "", false
	}
	text := src[inner[0].end:inner[len(inner)-1].start]
	if cut := strings.IndexAny(text, "?#"); cut >= 0 {
		text = text[:cut]
	}
	if strings.ContainsAny(text, "${}`\\") {
		return "", false
	}
	return text, true
}

func browserJSFile(name string) bool {
	return slices.Contains([]string{".mjs", ".js", ".cjs"}, path.Ext(name))
}

// browserJSGraph reads every script under root (any directory depth) and
// returns each one's imports, by root-relative path. root is the directory
// base of the checkout (web), so a relative specifier is resolved, as Node
// and internal/archtest do, from the importing file's repo-relative path:
// '../../web/jstest/x.mjs' from web/jstest/a.mjs is web/jstest/x.mjs, the
// same file. Only then is scope decided: a target outside base is a leaf,
// never read or followed, so a chain through a module outside web/ is not
// checked. That is the deliberate boundary of claim 1.8, said in
// web/README.md. Relative imports of a missing file and dynamic imports with no literal
// path are problems.
func browserJSGraph(root fs.FS, base string) (map[string][]string, []string) {
	graph := map[string][]string{}
	var problems []string
	err := fs.WalkDir(root, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !browserJSFile(file) {
			return err
		}
		src, err := fs.ReadFile(root, file)
		if err != nil {
			return err
		}
		graph[file] = nil
		specs, unresolved := browserJSImports(string(src))
		for _, u := range unresolved {
			problems = append(problems, fmt.Sprintf("%s:%s", file, u))
		}
		for _, spec := range specs {
			if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
				continue // node:, package names
			}
			if cut := strings.IndexAny(spec, "?#"); cut >= 0 {
				spec = spec[:cut]
			}
			target, inside := strings.CutPrefix(path.Join(base, path.Dir(file), spec), base+"/")
			// A target outside web/ is a leaf by design: the scan reads only
			// web/, so it never follows that module's own imports, even one
			// leading back into web/jstest. This is the stated limit of the
			// claim (web/README.md), not an oversight.
			if !inside || !browserJSFile(target) {
				continue
			}
			if _, statErr := fs.Stat(root, target); statErr != nil {
				problems = append(problems, fmt.Sprintf("%s: imports %s, which does not exist", file, spec))
				continue
			}
			graph[file] = append(graph[file], target)
		}
		return nil
	})
	if err != nil {
		problems = append(problems, err.Error())
	}
	return graph, problems
}

// browserJSReach is every file reachable from start through any chain of
// imports (start itself only when a cycle leads back to it).
func browserJSReach(graph map[string][]string, start string) map[string]bool {
	seen := map[string]bool{}
	queue := slices.Clone(graph[start])
	for len(queue) > 0 {
		file := queue[0]
		queue = queue[1:]
		if seen[file] {
			continue
		}
		seen[file] = true
		queue = append(queue, graph[file]...)
	}
	return seen
}

// browserPayloadScopeProblems is the scope rule over every script in root
// (the checkout's web directory), whose dir holds the test files: harness.mjs (installFetch) reaches neither
// checker, and nothing that is or reaches family-app-boot.mjs reaches (or
// is) one. The graph spans all of root, so a chain that leaves dir but stays
// inside web/ (an import of '../jstest/x.mjs', a helper beside dir) is
// followed; a chain through a module outside web/ is not (a known limit, see
// browserJSGraph). Names are reported relative to dir.
func browserPayloadScopeProblems(root fs.FS, dir string) []string {
	graph, problems := browserJSGraph(root, browserWebRoot)
	in := func(name string) string { return path.Join(dir, name) }
	rel := func(file string) string {
		if dir == "." {
			return file
		}
		if name, ok := strings.CutPrefix(file, dir+"/"); ok {
			return name
		}
		return strings.Repeat("../", strings.Count(dir, "/")+1) + file
	}
	harness, appBoot := in(jstestHarness), in(jstestAppBoot)
	for _, file := range []string{harness, appBoot} {
		if _, ok := graph[file]; !ok {
			problems = append(problems, rel(file)+" is missing, so the scope rule would hold vacuously")
		}
	}
	checkers := []string{in(jstestTypedFile), in(jstestWireFile)}
	for _, file := range slices.Sorted(maps.Keys(graph)) {
		reach := browserJSReach(graph, file)
		for _, checker := range checkers {
			if !reach[checker] && file != checker {
				continue
			}
			if file == harness {
				problems = append(problems, fmt.Sprintf("%s reaches %s: installFetch must stay unchecked", rel(file), rel(checker)))
			}
			if file == appBoot || reach[appBoot] {
				problems = append(problems, fmt.Sprintf("%s is or reaches %s and reaches %s: app tests and fixtures stay unchecked", rel(file), rel(appBoot), rel(checker)))
			}
		}
	}
	sort.Strings(problems)
	return problems
}

func TestBrowserPayloadScope(t *testing.T) {
	for _, problem := range browserPayloadScopeProblems(os.DirFS("."), "jstest") {
		t.Error(problem)
	}

	app := "import { x } from './family-app-boot.mjs';\n"
	tests := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"clean tree", map[string]string{
			jstestHarness: "export const installFetch = 1;\n", jstestAppBoot: "import { installFetch } from './harness.mjs';\n",
			"a.test.mjs": app, "dev.test.mjs": "import './typed-fetch.mjs';\n",
			jstestTypedFile:           "import { installFetch } from './harness.mjs';\nimport { w } from './wire-check.mjs';\n",
			jstestWireFile:            "import { API_ROUTES } from '../app/js/contract.gen.js';\n",
			"/app/js/contract.gen.js": "",
		}, nil},
		{"app test imports typed-fetch", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"a.test.mjs": app + "import './typed-fetch.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"app test imports wire-check", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestWireFile: "",
			"a.test.mjs": app + "import { w } from './wire-check.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs"}},
		{"through a shared helper", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"helper.mjs": "import { installTypedFetch } from './typed-fetch.mjs';\n",
			"a.test.mjs": app + "import { h } from './helper.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"helper that is an app test's dependency and a checker's user", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"quests-fixture.mjs": "import { installTypedFetch } from './typed-fetch.mjs';\n",
			"a.test.mjs":         app + "import { q } from './quests-fixture.mjs';\n",
			"dev.test.mjs":       "import { q } from './quests-fixture.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"through a re-export", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestWireFile: "",
			"barrel.mjs": "export * from './wire-check.mjs';\n",
			"a.test.mjs": app + "export { w } from './barrel.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs"}},
		{"through a .js helper", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"helper.js":  "import './typed-fetch.mjs';\nimport './family-app-boot.mjs';\n",
			"a.test.mjs": "import './helper.js';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs", "helper.js is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"through a .cjs helper", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"helper.cjs": "import('./typed-fetch.mjs');\n",
			"a.test.mjs": app + "import './helper.cjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"through a subdirectory", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"fixtures/f.mjs": "import '../typed-fetch.mjs';\n",
			"a.test.mjs":     app + "import './fixtures/f.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"the boot file itself imports a checker", map[string]string{
			jstestHarness: "", jstestAppBoot: "import './typed-fetch.mjs';\n", jstestTypedFile: "",
		}, []string{"family-app-boot.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"app boot reached by a dynamic import", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"a.test.mjs": "import './typed-fetch.mjs';\nawait import(`./family-app-boot.mjs?n=${n}`);\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"harness imports typed-fetch", map[string]string{
			jstestHarness: "import { i } from './typed-fetch.mjs';\n", jstestAppBoot: "", jstestTypedFile: "",
		}, []string{"harness.mjs reaches typed-fetch.mjs: installFetch must stay unchecked"}},
		{"harness imports wire-check through a helper", map[string]string{
			jstestHarness: "import './helper.mjs';\n", jstestAppBoot: "", jstestWireFile: "",
			"helper.mjs": "export * as w from './wire-check.mjs';\n",
		}, []string{"harness.mjs reaches wire-check.mjs: installFetch must stay unchecked"}},
		{"harness imports a checker under another name", map[string]string{
			jstestHarness: "import { installTypedFetch as installFetch } from './typed-fetch.mjs';\n", jstestAppBoot: "", jstestTypedFile: "",
		}, []string{"harness.mjs reaches typed-fetch.mjs"}},
		{"harness imports a checker dynamically", map[string]string{
			jstestHarness: "const m = await import('./wire-check.mjs');\n", jstestAppBoot: "", jstestWireFile: "",
		}, []string{"harness.mjs reaches wire-check.mjs"}},
		{"harness reaches a checker in a cycle", map[string]string{
			jstestHarness: "import './a.mjs';\n", jstestAppBoot: "", jstestTypedFile: "import './harness.mjs';\n",
			"a.mjs": "import './b.mjs';\n", "b.mjs": "import './a.mjs';\nimport './typed-fetch.mjs';\n",
		}, []string{"harness.mjs reaches typed-fetch.mjs"}},
		{"dynamic import of a variable", map[string]string{
			jstestHarness: "const m = await import(mod);\n", jstestAppBoot: "",
		}, []string{"harness.mjs:1:17: import(mod) path is not a literal"}},
		{"dynamic import of a conditional", map[string]string{
			jstestHarness: "", jstestAppBoot: "await import(cond ? a : b);\n",
		}, []string{"family-app-boot.mjs:1:7: import(cond ? a : b) path is not a literal"}},
		{"dynamic import of a template with a substitution in the path", map[string]string{
			jstestHarness: "", jstestAppBoot: "await import(`./${name}.mjs`);\n",
		}, []string{"path is not a literal"}},
		{"dynamic import of an empty call", map[string]string{
			jstestHarness: "", jstestAppBoot: "await import();\n",
		}, []string{"path is not a literal"}},
		{"import of a missing file", map[string]string{
			jstestHarness: "", jstestAppBoot: "import './gone.mjs';\n",
		}, []string{"family-app-boot.mjs: imports ./gone.mjs, which does not exist"}},
		{"missing harness or boot file", map[string]string{"a.mjs": ""}, []string{"harness.mjs is missing", "family-app-boot.mjs is missing"}},
		{"imports in comments and strings do not count", map[string]string{
			jstestHarness: "// import './typed-fetch.mjs';\nconst s = \"import './wire-check.mjs'\";\n/* import './typed-fetch.mjs' */\n", jstestAppBoot: "", jstestTypedFile: "",
		}, nil},
		{"importing contract.gen.js is not flagged", map[string]string{
			jstestHarness: "import { LIMITS } from '../app/js/contract.gen.js';\n", jstestAppBoot: app + "import '../app/js/contract.gen.js';\n",
			"/app/js/contract.gen.js": "",
		}, nil},
		{"a static test importing typed-fetch is allowed", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "", "dev.test.mjs": "import { installTypedFetch } from './typed-fetch.mjs';\n",
		}, nil},
		{"app-client imports beyond jstest are leaves", map[string]string{
			jstestHarness: "await import(`../static/js/app.js?run=${n}`);\n", jstestAppBoot: "await import('../app/js/store.js');\nawait import(`../app/js/app.js?boot=${n}`);\n",
			"/static/js/app.js": "", "/app/js/store.js": "", "/app/js/app.js": "",
		}, nil},
		// Chains that leave jstest (a leading / is a path from web/, outside jstest).
		{"jstest app test imports wire-check as ../jstest/wire-check.mjs", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestWireFile: "",
			"a.test.mjs": app + "import '../jstest/wire-check.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs"}},
		{"app test beside jstest imports wire-check through ../jstest", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestWireFile: "",
			"/apptest/a.test.mjs": "import '../jstest/family-app-boot.mjs';\nimport '../jstest/wire-check.mjs';\n",
		}, []string{"../apptest/a.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs"}},
		{"jstest app test reaches typed-fetch through an outside helper", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"/helpers/h.mjs": "import '../jstest/typed-fetch.mjs';\n",
			"a.test.mjs":     app + "import '../helpers/h.mjs';\n",
		}, []string{"a.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs"}},
		{"harness reaches wire-check through an outside helper", map[string]string{
			jstestHarness: "import '../shared/w.mjs';\n", jstestAppBoot: "", jstestWireFile: "",
			"/shared/w.mjs": "export * from '../jstest/wire-check.mjs';\n",
		}, []string{"harness.mjs reaches wire-check.mjs"}},
		{"outside helper importing a missing jstest file", map[string]string{
			jstestHarness: "", jstestAppBoot: "",
			"/shared/w.mjs": "import '../jstest/gone.mjs';\n",
		}, []string{"shared/w.mjs: imports ../jstest/gone.mjs, which does not exist"}},
		// Alternate spellings of the same relative path resolve to one file.
		{"app test imports wire-check by alternate relative spellings", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestWireFile: "", jstestTypedFile: "",
			"a.test.mjs": app + "import './../jstest/wire-check.mjs';\n",
			"b.test.mjs": app + "import './x/../typed-fetch.mjs';\n",
			"c.test.mjs": app + "export * from './/wire-check.mjs?v=1';\n",
			"d.test.mjs": "import '../jstest/./family-app-boot.mjs';\nawait import('./../jstest/typed-fetch.mjs#x');\n",
		}, []string{
			"a.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs",
			"b.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs",
			"c.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs",
			"d.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs",
		}},
		// One specifier that leaves web through the checkout root and comes back
		// is resolved from the importer's repo-relative path, as Node resolves
		// it. A chain through a separate module outside web is not followed.
		{"app test imports wire-check through the checkout root and back into web", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestWireFile: "", jstestTypedFile: "",
			"a.test.mjs":  app + "import '../../web/jstest/wire-check.mjs';\n",
			"b.test.mjs":  app + "await import('../../web/./jstest/../jstest/typed-fetch.mjs');\n",
			"/t.test.mjs": "import './jstest/family-app-boot.mjs';\nexport * from '../web/jstest/typed-fetch.mjs';\n",
		}, []string{
			"a.test.mjs is or reaches family-app-boot.mjs and reaches wire-check.mjs",
			"b.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs",
			"../t.test.mjs is or reaches family-app-boot.mjs and reaches typed-fetch.mjs",
		}},
		{"harness reaches a checker through the checkout root", map[string]string{
			jstestHarness: "import '../../web/jstest/wire-check.mjs';\n", jstestAppBoot: "", jstestWireFile: "",
		}, []string{"harness.mjs reaches wire-check.mjs"}},
		{"a missing file reached through the checkout root is a problem", map[string]string{
			jstestHarness: "", jstestAppBoot: "import '../../web/jstest/gone.mjs';\n",
		}, []string{"family-app-boot.mjs: imports ../../web/jstest/gone.mjs, which does not exist"}},
		{"a path into another directory of the checkout is a leaf", map[string]string{
			jstestHarness: "import '../../webx/jstest/wire-check.mjs';\nimport '../../../web/jstest/wire-check.mjs';\n", jstestAppBoot: "",
		}, nil},
		// The deliberate boundary of claim 1.8: a module outside web is a leaf,
		// so whatever it imports is not followed and nothing is reported.
		{"a chain through a module outside web is not followed (known limit)", map[string]string{
			jstestHarness: "import '../../.github/scripts/shared.mjs';\n", jstestAppBoot: "", jstestTypedFile: "",
			"a.test.mjs": app + "import '../../.github/scripts/shared.mjs';\n",
		}, nil},
		{"an outside test using a checker without the app boot is allowed", map[string]string{
			jstestHarness: "", jstestAppBoot: "", jstestTypedFile: "",
			"/dev.test.mjs": "import './jstest/typed-fetch.mjs';\n",
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			files := fstest.MapFS{}
			for name, src := range tc.files {
				if outside, ok := strings.CutPrefix(name, "/"); ok {
					name = outside
				} else {
					name = "jstest/" + name
				}
				files[name] = &fstest.MapFile{Data: []byte(src)}
			}
			got := browserPayloadScopeProblems(files, "jstest")
			if len(got) != len(tc.want) {
				t.Fatalf("problems = %q, want %d matching %q", got, len(tc.want), tc.want)
			}
			for _, want := range tc.want {
				if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, want) }) {
					t.Fatalf("problems = %q, want one containing %q", got, want)
				}
			}
		})
	}
}
