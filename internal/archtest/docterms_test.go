package archtest

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	mdast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	tableast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

const (
	apiTermsDoc = "docs/API.md"
	apiTermsGo  = "internal/http/handlers/combos.go"
)

// Read the combo write field from its declaration, not from an example or a
// second hard-coded copy of the wire name.
func comboQuestIDsJSONName(src []byte) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), apiTermsGo, src, 0)
	if err != nil {
		return "", err
	}
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.TYPE {
			continue
		}
		for _, spec := range group.Specs {
			typ := spec.(*ast.TypeSpec)
			st, ok := typ.Type.(*ast.StructType)
			if typ.Name.Name != "comboRequest" || !ok {
				continue
			}
			for _, field := range st.Fields.List {
				if len(field.Names) != 1 || field.Names[0].Name != "QuestIDs" || field.Tag == nil {
					continue
				}
				tag, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					return "", fmt.Errorf("%s: comboRequest.QuestIDs: %w", apiTermsGo, err)
				}
				name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
				if name != "" && name != "-" {
					return name, nil
				}
			}
		}
	}
	return "", fmt.Errorf("%s: comboRequest.QuestIDs needs an explicit JSON name", apiTermsGo)
}

func apiTermsSection(doc mdast.Node, src []byte, name string) (*mdast.Heading, error) {
	var found *mdast.Heading
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		h, ok := n.(*mdast.Heading)
		if !ok || h.Level != 3 {
			continue
		}
		title, _, _ := strings.Cut(inlineText(h, src), " ")
		if title == name {
			if found != nil {
				return nil, fmt.Errorf("%s: duplicate %s section", apiTermsDoc, name)
			}
			found = h
		}
	}
	if found == nil {
		return nil, fmt.Errorf("%s: missing %s section", apiTermsDoc, name)
	}
	return found, nil
}

func apiTermsCodeSpan(n mdast.Node, src []byte) string {
	span, ok := n.(*mdast.CodeSpan)
	if !ok {
		return ""
	}
	return inlineText(span, src)
}

func comboWriteDocumentsField(row *tableast.TableRow, src []byte, route, name string) bool {
	endpoint := row.FirstChild()
	if endpoint == nil || apiTermsCodeSpan(endpoint.FirstChild(), src) != route {
		return false
	}
	body := endpoint.NextSibling()
	if body == nil {
		return false
	}
	for _, field := range strings.Split(apiTermsCodeSpan(body.FirstChild(), src), ",") {
		if strings.TrimSpace(field) == name {
			return true
		}
	}
	return false
}

func checkComboQuestDocs(doc mdast.Node, src []byte, name string) error {
	heading, err := apiTermsSection(doc, src, "Combos")
	if err != nil {
		return err
	}
	intro, ok := heading.NextSibling().(*mdast.Paragraph)
	if !ok || !strings.HasPrefix(inlineText(intro, src), "Combos associate two or more quests ") {
		return fmt.Errorf("%s: Combos must open by identifying quests as combo members", apiTermsDoc)
	}
	var validation, post, put bool
	for n := intro.NextSibling(); n != nil; n = n.NextSibling() {
		if h, ok := n.(*mdast.Heading); ok && h.Level <= heading.Level {
			break
		}
		switch block := n.(type) {
		case *mdast.Paragraph:
			if !strings.HasPrefix(inlineText(block, src), "Validation is per field:") {
				continue
			}
			for c := block.FirstChild(); c != nil; c = c.NextSibling() {
				if apiTermsCodeSpan(c, src) == name {
					description, ok := c.NextSibling().(*mdast.Text)
					validation = validation || (ok && strings.HasPrefix(string(description.Segment.Value(src)), " (array of at least 2 distinct existing household quest IDs)"))
				}
			}
		case *tableast.Table:
			for child := block.FirstChild(); child != nil; child = child.NextSibling() {
				if row, ok := child.(*tableast.TableRow); ok {
					post = post || comboWriteDocumentsField(row, src, "POST /households/{id}/combos", name)
					put = put || comboWriteDocumentsField(row, src, "PUT /households/{id}/combos/{comboId}", name)
				}
			}
		}
	}
	if !validation || !post || !put {
		return fmt.Errorf("%s: Combos must document %q as the household quest ID array in validation and both write bodies (from %s: comboRequest.QuestIDs)", apiTermsDoc, name, apiTermsGo)
	}
	return nil
}

const apiTermsRetiredRoute = "/households/{id}/chores"

var apiTermsRetiredStem = regexp.MustCompile(`(?i)chore`)

func apiTermsRetirementParagraph(doc mdast.Node, src []byte) (*mdast.Paragraph, error) {
	quests, err := apiTermsSection(doc, src, "Quests")
	if err != nil {
		return nil, err
	}
	if p, ok := quests.NextSibling().(*mdast.Paragraph); ok {
		for c := p.FirstChild(); c != nil; c = c.NextSibling() {
			if apiTermsCodeSpan(c, src) == apiTermsRetiredRoute {
				return p, nil
			}
		}
	}
	return nil, fmt.Errorf("%s: Quests must open with the retirement paragraph declaring `%s`", apiTermsDoc, apiTermsRetiredRoute)
}

func apiTermsSourceLine(src []byte, offset int) int {
	return 1 + bytes.Count(src[:offset], []byte("\n"))
}

// Scan the raw file, including tables, examples and comments. Only source
// segments belonging to the parsed retirement paragraph are exempt.
func checkRetiredAPITerm(src []byte, retirement *mdast.Paragraph) error {
	var problems []error
	var allowed []text.Segment
	if retirement != nil {
		allowed = retirement.Lines().Sliced(0, retirement.Lines().Len())
	}
	for _, match := range apiTermsRetiredStem.FindAllIndex(src, -1) {
		exempt := false
		for _, segment := range allowed {
			if segment.Start <= match[0] && match[1] <= segment.Stop {
				exempt = true
				break
			}
		}
		if !exempt {
			problems = append(problems, fmt.Errorf("%s:%d: retired term %q outside the Quests retirement paragraph", apiTermsDoc, apiTermsSourceLine(src, match[0]), src[match[0]:match[1]]))
		}
	}
	return errors.Join(problems...)
}

func checkAPIDocQuestTerms(src, handler []byte) error {
	doc := goldmark.New(goldmark.WithExtensions(extension.Table)).Parser().Parse(text.NewReader(src))
	retirement, retirementErr := apiTermsRetirementParagraph(doc, src)
	name, nameErr := comboQuestIDsJSONName(handler)
	var comboErr error
	if nameErr == nil {
		comboErr = checkComboQuestDocs(doc, src, name)
	}
	return errors.Join(retirementErr, checkRetiredAPITerm(src, retirement), nameErr, comboErr)
}

func TestAPIDocQuestTerms(t *testing.T) {
	root, _ := moduleRoot(t)
	src, err := os.ReadFile(filepath.Join(root, apiTermsDoc))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := os.ReadFile(filepath.Join(root, apiTermsGo))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("RealFiles", func(t *testing.T) {
		if err := checkAPIDocQuestTerms(src, handler); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("HandlerTagDrift", func(t *testing.T) {
		const newName = "member_quest_ids"
		driftedHandler := strings.Replace(string(handler), `json:"quest_ids"`, `json:"`+newName+`"`, 1)
		if driftedHandler == string(handler) {
			t.Fatal("fixture did not change the handler's JSON tag")
		}
		if err := checkAPIDocQuestTerms(src, []byte(driftedHandler)); err == nil || !strings.Contains(err.Error(), newName) {
			t.Fatalf("expected API docs to be out of sync with %q, got %v", newName, err)
		}
		syncedDoc := strings.ReplaceAll(string(src), "quest_ids", newName)
		if err := checkAPIDocQuestTerms([]byte(syncedDoc), []byte(driftedHandler)); err != nil {
			t.Fatalf("docs and handler should agree after updating both: %v", err)
		}
	})
	t.Run("RetiredTermOutsideNote", func(t *testing.T) {
		for _, tc := range []struct{ name, addition string }{
			{"uppercase prose", "Chores are available."},
			{"code span", "Use `chore_id`."},
			{"table cell", "| Resource |\n|---|\n| Chores |"},
			{"fenced code", "```json\n{\"chore_id\": 1}\n```"},
			{"comment", "<!-- chore -->"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				const prefix = "\n\n### Fixture\n\n"
				fixture := string(src) + prefix + tc.addition + "\n"
				line := 1 + strings.Count(string(src)+prefix, "\n")
				if tc.name == "table cell" {
					line += 2
				} else if tc.name == "fenced code" {
					line++
				}
				want := fmt.Sprintf("%s:%d: retired term", apiTermsDoc, line)
				if err := checkAPIDocQuestTerms([]byte(fixture), handler); err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("expected %q, got %v", want, err)
				}
			})
		}
	})
}
