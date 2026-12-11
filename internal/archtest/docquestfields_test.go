package archtest

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const questFieldsGo = "internal/http/handlers/dto.go"

// questJSONNames reads every wire name of questJSON from its declaration, so
// the doc is checked against the one source of the quest's fields.
func questJSONNames(src []byte) ([]string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), questFieldsGo, src, 0)
	if err != nil {
		return nil, err
	}
	var names []string
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		typ, ok := n.(*ast.TypeSpec)
		if !ok || typ.Name.Name != "questJSON" {
			return true
		}
		st, ok := typ.Type.(*ast.StructType)
		if !ok {
			return false
		}
		found = true
		for _, field := range st.Fields.List {
			if field.Tag == nil {
				continue
			}
			tag, err := strconv.Unquote(field.Tag.Value)
			if err != nil {
				continue
			}
			name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
			if name != "" && name != "-" {
				names = append(names, name)
			}
		}
		return false
	})
	if !found {
		return nil, fmt.Errorf("%s: questJSON not found", questFieldsGo)
	}
	return names, nil
}

var (
	questFieldList = regexp.MustCompile("(?m)^Quest: `([^`]*)`")
	// clientScaling is guidance for a client to compute scaled stars itself
	// from points_percent; the server sends them on member_stars instead.
	clientScaling = regexp.MustCompile(`round_half_up\(|×\s*points_percent|\*\s*points_percent`)
)

func checkAPIDocQuestFields(doc, handler []byte) error {
	want, err := questJSONNames(handler)
	if err != nil {
		return err
	}
	var problems []error
	m := questFieldList.FindSubmatch(doc)
	if m == nil {
		return fmt.Errorf("%s: no `Quest: ` field list", apiTermsDoc)
	}
	var got []string
	for _, f := range strings.Split(string(m[1]), ",") {
		got = append(got, strings.TrimSpace(f))
	}
	for _, name := range want {
		if !slices.Contains(got, name) {
			problems = append(problems, fmt.Errorf("%s: Quest field list misses %q (from %s: questJSON)", apiTermsDoc, name, questFieldsGo))
		}
	}
	for _, name := range got {
		if !slices.Contains(want, name) {
			problems = append(problems, fmt.Errorf("%s: Quest field list has %q, not on questJSON in %s", apiTermsDoc, name, questFieldsGo))
		}
	}
	if loc := clientScaling.FindIndex(doc); loc != nil {
		problems = append(problems, fmt.Errorf("%s:%d: tells clients to scale stars themselves; they read member_stars", apiTermsDoc, apiTermsSourceLine(doc, loc[0])))
	}
	return errors.Join(problems...)
}

func TestAPIDocQuestFields(t *testing.T) {
	root, _ := moduleRoot(t)
	doc, err := os.ReadFile(filepath.Join(root, apiTermsDoc))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := os.ReadFile(filepath.Join(root, questFieldsGo))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("RealFiles", func(t *testing.T) {
		if err := checkAPIDocQuestFields(doc, handler); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("EveryFieldMissingFromDoc", func(t *testing.T) {
		names, err := questJSONNames(handler)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(names, "member_stars") {
			t.Fatalf("questJSON names %v lack member_stars", names)
		}
		list := questFieldList.FindSubmatch(doc)
		for _, name := range names {
			var kept []string
			for _, f := range strings.Split(string(list[1]), ",") {
				if strings.TrimSpace(f) != name {
					kept = append(kept, strings.TrimSpace(f))
				}
			}
			drifted := strings.Replace(string(doc), "Quest: `"+string(list[1])+"`", "Quest: `"+strings.Join(kept, ", ")+"`", 1)
			if err := checkAPIDocQuestFields([]byte(drifted), handler); err == nil || !strings.Contains(err.Error(), strconv.Quote(name)) {
				t.Errorf("dropping %q from the doc: got %v", name, err)
			}
		}
	})
	t.Run("FieldRemovedFromHandler", func(t *testing.T) {
		drifted := mutate(t, string(handler), "`json:\"member_stars\"`", "`json:\"-\"`")
		if err := checkAPIDocQuestFields(doc, []byte(drifted)); err == nil || !strings.Contains(err.Error(), `"member_stars", not on questJSON`) {
			t.Fatalf("expected a stale member_stars in the doc, got %v", err)
		}
	})
	t.Run("ClientScalingGuidance", func(t *testing.T) {
		for _, line := range []string{
			"A client shows `round_half_up(value × points_percent / 100)`.",
			"Compute value × points_percent / 100.",
			"stars = points * points_percent / 100",
		} {
			if err := checkAPIDocQuestFields([]byte(string(doc)+"\n\n"+line+"\n"), handler); err == nil || !strings.Contains(err.Error(), "scale stars themselves") {
				t.Errorf("%q: got %v", line, err)
			}
		}
	})
}
