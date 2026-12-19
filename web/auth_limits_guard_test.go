package web

import (
	"strconv"
	"strings"
	"testing"
)

// Closed list of auth and PIN consumers. Each row is also exercised against a
// same-value or locally redirected replacement in the real served source.
var authLimitChecks = map[string][]struct {
	formLimitSite
	replacement string // %pin% and %max% use today's generated values
}{
	"app/js/auth.js": {
		{formLimitSite{"function authView", "password input", "const password = field('Password', @input({ name: 'password', type: 'password', autocomplete: isSignup ? 'new-password' : 'current-password', required: true })@,"}, "input({ name: 'password', type: 'password', autocomplete: isSignup ? 'new-password' : 'current-password', required: true, maxLength: LIMITS.MAX_PASSWORD_BYTES })"},
		{formLimitSite{"function resetView", "reset password input", "const password = field('New password', @input({ name: 'password', type: 'password', autocomplete: 'new-password', required: true })@,"}, "input({ name: 'password', type: 'password', autocomplete: 'new-password', required: true, minLength: 8 })"},
		{formLimitSite{"function loadPasswordMinimum", "minimum config read", "const minimum = @(await authConfig())?.password_min_length@;"}, "8"},
		{formLimitSite{"function loadPasswordMinimum", "minimum config range", "minimum <= @LIMITS.MAX_PASSWORD_BYTES@) {"}, "%max%"},
		{formLimitSite{"function loadPasswordMinimum", "minimum guidance", "if (Number.isSafeInteger(minimum) && minimum > 0 && minimum <= LIMITS.MAX_PASSWORD_BYTES) {\n      hint.textContent = @`At least ${minimum} bytes.`@;"}, "'At least 8 bytes.'"},
		{formLimitSite{"function passwordProblem", "UTF-8 measurement", "const bytes = @passwordEncoder.encode(value).length@;"}, "value.length"},
		{formLimitSite{"function passwordProblem", "password ceiling", "if (bytes > @LIMITS.MAX_PASSWORD_BYTES@) return"}, "%max%"},
		{formLimitSite{"function passwordProblem", "ceiling message", "if (bytes > LIMITS.MAX_PASSWORD_BYTES) return @`Use at most ${LIMITS.MAX_PASSWORD_BYTES} bytes.`@;"}, "'Use at most %max% bytes.'"},
		{formLimitSite{"function passwordProblem", "password minimum", "if (minimum !== undefined && bytes < @minimum@) return"}, "8"},
		{formLimitSite{"function passwordProblem", "minimum message", "if (minimum !== undefined && bytes < minimum) return @`Use at least ${minimum} bytes.`@;"}, "'Use at least 8 bytes.'"},
		{formLimitSite{"function authView", "signup config wiring", "(isSignup ? name : email).querySelector('input').focus();\n  if (isSignup) @loadPasswordMinimum(password).then((value) => { minimum = value; })@;"}, "localMinimum(password)"},
		{formLimitSite{"function resetView", "reset config wiring", "password.querySelector('input').focus();\n  @loadPasswordMinimum(password).then((value) => { minimum = value; })@;"}, "localMinimum(password)"},
		{formLimitSite{"function authView/function send", "auth submit", "const passwordMsg = @passwordProblem(secret, minimum)@;"}, "localPasswordProblem(secret, 8)"},
		{formLimitSite{"function resetView/function send", "reset submit", "const passwordMsg = @passwordProblem(secret, minimum)@;"}, "localPasswordProblem(secret, 8)"},
	},
	"app/js/grownups-member.js": {
		{formLimitSite{"function memberSheet", "member PIN help", "'Leave empty to keep the current code.' : @`${LIMITS.PIN_DIGITS} digits. Kids type it to open their page.`@);"}, "'%pin% digits. Kids type it to open their page.'"},
		{formLimitSite{"function memberSheet/function send", "member PIN check", "if (p && !@validPin(p)@) { pin.setError("}, `/^\d{%pin%}$/.test(p)`},
		{formLimitSite{"function memberSheet/function send", "member PIN error", "if (p && !validPin(p)) { pin.setError(@`Use exactly ${LIMITS.PIN_DIGITS} digits.`@);"}, "'Use exactly %pin% digits.'"},
	},
	"app/js/grownups.js": {
		{formLimitSite{"function familyTab", "empty family PIN copy", "'No one here yet', @`Add each kid with a name and an optional ${LIMITS.PIN_DIGITS}-digit secret code.`@,"}, "'Add each kid with a name and an optional %pin%-digit secret code.'"},
		{formLimitSite{"function settingsTab", "admin PIN check", "const p = newPin.querySelector('input').value.trim();\n      if (!@validPin(p)@) { newPin.setError("}, `/^\d{%pin%}$/.test(p)`},
		{formLimitSite{"function settingsTab", "admin PIN error", "if (!validPin(p)) { newPin.setError(@`Use exactly ${LIMITS.PIN_DIGITS} digits.`@);"}, "'Use exactly %pin% digits.'"},
	},
	"app/js/pin-input.js": {
		{formLimitSite{"", "PIN pattern width", "const pinPattern = @`[0-9]{${LIMITS.PIN_DIGITS}}`@;"}, "'[0-9]{%pin%}'"},
		{formLimitSite{"", "PIN validator", "const validPin = (value) => @new RegExp(`^(?:${pinPattern})$`).test(value)@;"}, `/^\d{%pin%}$/.test(value)`},
		{formLimitSite{"", "PIN input max", "autocomplete: 'off', maxLength: @LIMITS.PIN_DIGITS@, pattern: pinPattern"}, "%pin%"},
		{formLimitSite{"", "PIN input pattern", "maxLength: LIMITS.PIN_DIGITS, pattern: @pinPattern@, placeholder:"}, "'[0-9]{%pin%}'"},
		{formLimitSite{"", "PIN placeholder", "pattern: pinPattern, placeholder: @'•'.repeat(LIMITS.PIN_DIGITS)@,"}, "'••••'"},
	},
	"app/js/ui.js": {
		{formLimitSite{"function pinPad", "keypad dots", "Array.from({ length: @LIMITS.PIN_DIGITS@ }, () => h('span'))"}, "%pin%"},
		{formLimitSite{"function pinPad", "keypad live width", "live.textContent = @`${pin.length} of ${LIMITS.PIN_DIGITS} digits`@;"}, "`${pin.length} of %pin% digits`"},
		{formLimitSite{"function pinPad", "keypad press threshold", "if (checking || pin.length >= @LIMITS.PIN_DIGITS@) return;"}, "%pin%"},
		{formLimitSite{"function pinPad", "keypad submit threshold", "if (pin.length < @LIMITS.PIN_DIGITS@) return;"}, "%pin%"},
	},
	"static/js/household.js": {
		{formLimitSite{"", "dev PIN pattern", "const PIN_RE = @new RegExp(`^[0-9]{${PIN_DIGITS}}$`)@;"}, `/^\d{%pin%}$/`},
		{formLimitSite{"function checkPin", "dev PIN validation", "if (!@PIN_RE.test(pin)@) {"}, `/^\d{%pin%}$/.test(pin)`},
		{formLimitSite{"function checkPin", "dev PIN message", "fields: { [field]: @`must be exactly ${PIN_DIGITS} digits`@ }"}, "'must be exactly %pin% digits'"},
		{formLimitSite{"function pinForm", "dev PIN placeholder", "autocomplete: 'off', placeholder: @`${PIN_DIGITS} digits`@ }"}, "'%pin% digits'"},
		{formLimitSite{"function pinForm", "dev PIN submit", "onSubmit: async (v) => {\n      @checkPin(v.pin)@;"}, "localCheckPin(v.pin)"},
	},
	"static/js/family.js": {
		{formLimitSite{"function renderFamily", "dev member PIN label", "{ name: 'pin', label: @`PIN (optional, ${PIN_DIGITS} digits)`@,"}, "'PIN (optional, %pin% digits)'"},
		{formLimitSite{"function renderFamily", "dev member PIN submit", "if (v.pin !== '') { @checkPin(v.pin)@; body.pin"}, "localCheckPin(v.pin)"},
	},
}

func checkAuthLimitBindings(file string, text []string, problem func(int, string)) {
	importName := func(name, module, next string) {
		checkFormLimitImport(text, name, module, func(i int) bool {
			return i+1 < len(text) && text[i+1] == next
		}, problem)
	}
	countName := func(name string, count int) {
		for _, word := range text {
			if word == name {
				count--
			}
		}
		if count != 0 {
			problem(0, "unexpected "+name+" binding or use")
		}
	}
	switch file {
	case "app/js/auth.js":
		importName("authConfig", "./api.js", "(")
		countName("authConfig", 2)
		countName("loadPasswordMinimum", 3)
		countName("passwordProblem", 3)
		for i, word := range text {
			switch strings.ToLower(strings.Trim(word, `"'`)) {
			case "minlength", "maxlength":
				problem(i, "auth password inputs cannot use native length attributes")
			}
		}
	case "app/js/pin-input.js":
		countName("pinPattern", 3)
	case "app/js/grownups.js", "app/js/grownups-member.js":
		countName("pinPattern", 0)
		// Each module imports validPin and calls it once: the grown-up PIN in
		// grownups.js, a kid's secret code in grownups-member.js.
		countName("validPin", 2)
		// The PIN helpers and the word-age field are bound to the modules
		// that own them, so a same-name local copy cannot stand in.
		pinHelpers := []string{"pinInput", "validPin"}
		for _, name := range pinHelpers {
			checkFormLimitImportOf(text, pinHelpers, name, "./pin-input.js", func(i int) bool {
				return i+1 < len(text) && text[i+1] == "(" && (i == 0 || text[i-1] != "function")
			}, problem)
		}
		if file == "app/js/grownups-member.js" {
			importName("wordAgeField", "./word-age.js", "(")
		}
	case "static/js/family.js":
		importName("PIN_DIGITS", "./household.js", "}")
		importName("checkPin", "./household.js", "(")
	case "static/js/household.js":
		// Only the mirror declaration and template substitutions may refer to the width.
		for i, word := range text {
			declaration := i >= 2 && text[i-2] == "export" && text[i-1] == "const"
			substitution := i >= 1 && i+1 < len(text) && text[i-1] == "{" && text[i+1] == "}"
			if word == "PIN_DIGITS" && !declaration && !substitution {
				problem(i, "unexpected PIN_DIGITS binding")
			}
		}
	}
}

func TestBrowserFormLimitsRejectAuthDrift(t *testing.T) {
	limits := readBrowserFormLimits(t)
	pin := strconv.Itoa(limits["PIN_DIGITS"])
	values := strings.NewReplacer("%pin%", pin, "%max%", strconv.Itoa(limits["MAX_PASSWORD_BYTES"]))
	mutate := func(file, src, before, after, want string) {
		t.Helper()
		if strings.Count(src, before) != 1 {
			t.Fatalf("mutation must identify one shipped site: %q", before)
		}
		changed := strings.Replace(src, before, after, 1)
		if got := strings.Join(browserFormLimitProblems(file, changed, limits), "\n"); !strings.Contains(got, want) {
			t.Errorf("expected %q, got %q", want, got)
		}
	}
	for file, sites := range authLimitChecks {
		client, path, _ := strings.Cut(file, "/")
		read := readApp
		if client == "static" {
			read = readStatic
		}
		src := read(t, path)
		for _, site := range sites {
			t.Run(site.field, func(t *testing.T) {
				prefix, rest, _ := strings.Cut(site.expression, "@")
				bound, suffix, _ := strings.Cut(rest, "@")
				tokens := browserCatchTokens(src)
				lo, hi, ok := formLimitScope(site.form, tokens, browserAPIFieldTokenText(src, tokens))
				if !ok {
					t.Fatalf("missing scope %s", site.form)
				}
				left, right := tokens[lo].start, len(src)
				if hi < len(tokens) {
					right = tokens[hi].start
				}
				before := prefix + bound + suffix
				active := src[left:right]
				if strings.Count(active, before) != 1 {
					t.Fatalf("mutation must identify one site in %s: %q", site.form, before)
				}
				changed := src[:left] + strings.Replace(active, before, prefix+values.Replace(site.replacement)+suffix, 1) + src[right:]
				if got := strings.Join(browserFormLimitProblems(file, changed, limits), "\n"); !strings.Contains(got, site.field+": expected ") {
					t.Errorf("expected diagnostic for %s, got %q", site.field, got)
				}
			})
		}
	}
	file := "static/js/household.js"
	src := readStatic(t, "js/household.js")
	mirror := "export const PIN_DIGITS = " + pin + ";"
	mutate(file, src, mirror, "export const PIN_DIGITS = 999;", "PIN mirror: expected ")
	mutate(file, src, mirror, mirror+"\n"+mirror, "PIN mirror: expected ")
	mutate(file, src, mirror, mirror+"\n{ const PIN_DIGITS = "+pin+"; }", "unexpected PIN_DIGITS binding")

	// grownups.js and grownups-member.js keep their PIN validator, and
	// grownups-member.js its word-age field, bound to the modules that own
	// them: a same-name copy keeps every call site and count unchanged, so
	// only the import origin can catch it.
	pinImport := "import { pinInput, validPin } from './pin-input.js';"
	localPin := "const validPin = (value) => /^\\d{" + pin + "}$/.test(value);"
	for _, c := range []struct{ file, path, anchor string }{
		{"app/js/grownups.js", "js/grownups.js", "async function settingsTab("},
		{"app/js/grownups-member.js", "js/grownups-member.js", "export function memberSheet("},
	} {
		src = readApp(t, c.path)
		mutate(c.file, src, pinImport, "import { pinInput, validPin } from './local-pin.js';", "expected named import of validPin from ./pin-input.js")
		mutate(c.file, src, pinImport, "import { pinInput } from './pin-input.js';\n"+localPin, "expected named import of validPin from ./pin-input.js")
		mutate(c.file, src, c.anchor, localPin+"\n"+c.anchor, "unexpected validPin binding")
		mutate(c.file, src, pinImport, "import { validPin, pinInput } from './pin-input.js';", "expected named import of pinInput from ./pin-input.js")
	}
	file = "app/js/grownups-member.js"
	src = readApp(t, "js/grownups-member.js")
	wordAgeImport := "import { wordAgeField } from './word-age.js';"
	mutate(file, src, wordAgeImport, "import { wordAgeField } from './word-age-copy.js';", "expected named import of wordAgeField from ./word-age.js")
	mutate(file, src, wordAgeImport, "const wordAgeField = () => null;", "expected named import of wordAgeField from ./word-age.js")
}
