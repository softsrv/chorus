package http_test

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// contractModule is the generated contract the browser reads; its API_TYPES
// publish each request field's wire type, the hand-decoded (json.RawMessage)
// ones from internal/http/handlers rawFieldTypes.
const contractModule = "../../web/app/js/contract.gen.js"

// rawWireTypes are the types a hand-decoded request field may be published
// with (handlers rawDeclarableTypes); no other request field uses them.
var rawWireTypes = []string{"integer", "integer|null", "date|null", "uuid|null"}

var apiTypeLine = regexp.MustCompile(`^\s*"(\w+Request)": (\{.*\}),?$`)
var apiTypeField = regexp.MustCompile(`"(\w+)":"([^"]+)"`)

// publishedRawFields reads the API_TYPES of a generated contract and returns
// each request field published with a raw wire type, keyed "type.field".
func publishedRawFields(src string) (map[string]string, error) {
	_, types, ok := strings.Cut(src, "export const API_TYPES = {")
	if !ok {
		return nil, fmt.Errorf("no API_TYPES in the contract")
	}
	types, _, _ = strings.Cut(types, "\n};")
	out := make(map[string]string)
	for line := range strings.SplitSeq(types, "\n") {
		m := apiTypeLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		for _, f := range apiTypeField.FindAllStringSubmatch(m[2], -1) {
			if slices.Contains(rawWireTypes, f[2]) {
				out[m[1]+"."+f[1]] = f[2]
			}
		}
	}
	return out, nil
}

// nullabilityProblem judges the server's answer to a body whose field key,
// published as published, was sent as JSON null: status is the response
// status and fields the validation error's field map. A type ending in |null
// must be accepted: the route answers a success. Any other must be refused
// with a 422 that names field. A 422 is never acceptance: an answer refusing
// some other field proves nothing about this one. "" is none.
func nullabilityProblem(key, published, field string, status int, fields map[string]string) string {
	success := status >= 200 && status <= 299
	msg, refused := fields[field]
	if strings.HasSuffix(published, "|null") {
		switch {
		case success:
			return ""
		case status == 422 && refused:
			return fmt.Sprintf("%s is published %q but the server refuses null on %s: %q", key, published, field, msg)
		default:
			return fmt.Sprintf("%s is published %q but null answered status %d (fields %v), not a success, so its nullability is unproven", key, published, status, fields)
		}
	}
	switch {
	case status == 422 && refused:
		return ""
	case success:
		return fmt.Sprintf("%s is published %q but the server accepts null on %s (status %d)", key, published, field, status)
	default:
		return fmt.Sprintf("%s is published %q but null answered status %d (fields %v), not a 422 naming %s", key, published, status, fields, field)
	}
}

func TestPublishedRawFields(t *testing.T) {
	src, err := os.ReadFile(contractModule)
	if err != nil {
		t.Fatal(err)
	}
	got, err := publishedRawFields(string(src))
	if err != nil {
		t.Fatal(err)
	}
	// The numeric, date and id json.RawMessage request fields of handlers
	// rawFieldTypes (not doneRequest.word, a string|null), and
	// setWordAgeRequest.word_age, a *int32 published integer|null.
	if len(got) != 15 {
		t.Errorf("contract publishes %d raw request fields, want 15: %v", len(got), got)
	}
	for key, want := range map[string]string{
		"pointsAdjustmentRequest.points": "integer",
		"rewardRequest.cost":             "integer",
		"questRequest.points":            "integer|null",
		"questRequest.event_start_date":  "date|null",
		"questRequest.for_member_id":     "uuid|null",
	} {
		if got[key] != want {
			t.Errorf("%s published %q, want %q", key, got[key], want)
		}
	}
	// Non-raw fields are not read: a string|null, a bool|null, a plain uuid.
	for _, key := range []string{"questRequest.shareable", "questActionRequest.pin", "fromLibraryRequest.library_id", "questRequest.name"} {
		if _, ok := got[key]; ok {
			t.Errorf("%s read as a raw field", key)
		}
	}
	fixture := "export const API_TYPES = {\n  \"aRequest\": {\"n\":\"integer|null\",\"s\":\"string|null\"},\n  \"aJSON\": {\"n\":\"integer\"},\n};\n"
	if got, err := publishedRawFields(fixture); err != nil || len(got) != 1 || got["aRequest.n"] != "integer|null" {
		t.Errorf("fixture read as %v, %v", got, err)
	}
	if _, err := publishedRawFields("export const API_FIELDS = [];"); err == nil {
		t.Error("a contract without API_TYPES was read")
	}
}

func TestNullabilityProblem(t *testing.T) {
	for _, tc := range []struct {
		label     string
		published string
		status    int
		fields    map[string]string
		want      string // "" is no problem
	}{
		{"required refused", "integer", 422, map[string]string{"points": "is required"}, ""},
		{"required refused beside another field", "integer", 422, map[string]string{"points": "is required", "name": "is required"}, ""},
		// The finding: points published integer|null while the validator
		// refuses the unset value null decodes to.
		{"nullable integer refused", "integer|null", 422, map[string]string{"points": "is required"}, `published "integer|null" but the server refuses null`},
		{"nullable integer accepted", "integer|null", 201, nil, ""},
		// A 422 on another field is never acceptance.
		{"nullable, only another field fails", "integer|null", 422, map[string]string{"member_ids": "Pick at least one kid."}, "not a success"},
		{"required accepted", "integer", 201, nil, `published "integer" but the server accepts null`},
		{"required, only another field fails", "integer", 422, map[string]string{"name": "is required"}, "not a 422 naming points"},
		{"nullable date refused", "date|null", 422, map[string]string{"points": "must be a valid date (YYYY-MM-DD)"}, "refuses null"},
		{"nullable uuid accepted", "uuid|null", 200, nil, ""},
		{"forbidden proves nothing", "integer", 403, nil, "status 403"},
		{"not found proves nothing", "integer|null", 404, nil, "status 404"},
		{"bad request proves nothing", "integer", 400, nil, "status 400"},
		{"server error proves nothing", "uuid|null", 500, nil, "status 500"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			got := nullabilityProblem("s.f", tc.published, "points", tc.status, tc.fields)
			switch {
			case tc.want == "" && got != "":
				t.Fatalf("unexpected problem: %s", got)
			case tc.want != "" && !strings.Contains(got, tc.want):
				t.Fatalf("problem %q does not contain %q", got, tc.want)
			}
		})
	}
}
