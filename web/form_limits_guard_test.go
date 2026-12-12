package web

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

type formLimitSite struct {
	form, field, expression string
}

// Each expression identifies the live initializer/check by its surrounding
// tokens, not by its line number or by the presence of a key somewhere in
// the module. @ is the exact bound expression (or pair of text bounds).
var formLimitSites = map[string][]formLimitSite{
	"app/js/auth.js": {
		{"function authView/function send", "display_name submit", "const nameMsg = isSignup && textProblem(displayName, @LIMITS.MIN_DISPLAY_NAME_RUNES, LIMITS.MAX_DISPLAY_NAME_RUNES@,"},
		{"function newPasswordPolicy", "password config minimum", "const min = @cfg?.password_min_bytes@;"},
		{"function newPasswordPolicy", "password config floor", "return Number.isInteger(min) && min >= @LIMITS.PASSWORD_MIN_BYTES_FLOOR@ ? min : null;"},
		{"function newPasswordPolicy", "password hint", "hint.textContent = @passwordGuidance(min)@;"},
		{"function authView", "signup password policy", "const policy = @isSignup ? newPasswordPolicy() : null@;"},
		{"function authView/function send", "signup password submit", "const problem = @passwordProblem(credential, await policy.ready)@;"},
		{"function resetView", "reset password policy", "const policy = @newPasswordPolicy()@;"},
		{"function resetView", "reset password submit", "const problem = @passwordProblem(credential, await policy.ready)@;"},
	},
	"app/js/form-limits.js": {
		{"function passwordGuidance", "password maximum hint", "const max = @LIMITS.PASSWORD_MAX_BYTES@;"},
		{"function passwordGuidance", "password default minimum hint", "if (min === null) return @`Default minimum: ${LIMITS.PASSWORD_MIN_BYTES_FLOOR} bytes (this server may require more). Maximum: ${max} bytes.`@;"},
		{"function passwordGuidance", "password live minimum hint", "if (min === null) return `Default minimum: ${LIMITS.PASSWORD_MIN_BYTES_FLOOR} bytes (this server may require more). Maximum: ${max} bytes.`; return @`Minimum: ${min} bytes. Maximum: ${max} bytes.`@ +"},
		{"function passwordProblem", "password byte length", "const length = @new TextEncoder().encode(value).length@;"},
		{"function passwordProblem", "password minimum validation", "const floor = @min ?? LIMITS.PASSWORD_MIN_BYTES_FLOOR@;"},
		{"function passwordProblem", "password maximum validation", "const max = @LIMITS.PASSWORD_MAX_BYTES@;"},
		{"function passwordProblem", "password minimum check", "if (length < @floor@) return"},
		{"function passwordProblem", "password maximum check", "if (length > @max@) return"},
	},
	"app/js/grownups.js": {
		{"", "PIN ASCII pattern", "const pinPattern = @`[0-9]{${LIMITS.PIN_DIGITS}}`@;"},
		{"", "PIN validation regex", "const pinRE = @new RegExp(`^${pinPattern}$`)@;"},
		{"", "PIN error guidance", "const pinError = @`Use exactly ${LIMITS.PIN_DIGITS} digits.`@;"},
		{"", "PIN maxlength", "const pinInput = () => input({ class: 'input pin-input', type: 'text', inputMode: 'numeric', autocomplete: 'off', maxLength: @LIMITS.PIN_DIGITS@,"},
		{"", "PIN pattern attribute", "maxLength: LIMITS.PIN_DIGITS, pattern: @pinPattern@,"},
		{"", "PIN placeholder", "pattern: pinPattern, placeholder: @'•'.repeat(LIMITS.PIN_DIGITS)@, attrs:"},
		{"", "empty family PIN guidance", "empty('🐣', 'No one here yet', @`Add each kid with a name and an optional ${LIMITS.PIN_DIGITS}-digit secret code.`@,"},
		{"function memberSheet", "optional member PIN guidance", "'Leave empty to keep the current code.' : @`${LIMITS.PIN_DIGITS} digits. Kids type it to open their page.`@);"},
		{"function memberSheet/function send", "optional member PIN check", "if (p && !@pinRE.test(p)@) { pin.setError(pinError); return; }"},
		{"function settingsTab", "grown-up PIN check", "const p = newPin.querySelector('input').value.trim(); if (!@pinRE.test(p)@) { newPin.setError(pinError); return; }"},
		{"function memberSheet/function send", "name add/rename", "const problem = (!m || n !== m.name) && textProblem(n, @LIMITS.MIN_MEMBER_NAME_RUNES, LIMITS.MAX_MEMBER_NAME_RUNES@,"},
		{"function settingsTab", "household name submit", "busy(saveHh, async () => { const n = goTrim(name.querySelector('input').value); const problem = textProblem(n, @LIMITS.MIN_HOUSEHOLD_NAME_RUNES, LIMITS.MAX_HOUSEHOLD_NAME_RUNES@,"},
		{"function comboSheet/function send", "name submit", "const problem = textProblem(n, @LIMITS.MIN_COMBO_NAME_RUNES, LIMITS.MAX_COMBO_NAME_RUNES@,"},
		{"function comboSheet", "bonus min", "const bonus = field('Bonus stars', input({ type: 'number', inputMode: 'numeric', min: @LIMITS.MIN_COMBO_BONUS_POINTS@,"},
		{"function questSheet/function send", "name submit", "const nameProblem = textProblem(n, @LIMITS.MIN_QUEST_NAME_RUNES, LIMITS.MAX_QUEST_NAME_RUNES@,"},
		{"function questSheet/function send", "plain notes submit", "const notesProblem = !isEv && textProblem(plainNotes, @LIMITS.MIN_QUEST_NOTES_RUNES, LIMITS.MAX_QUEST_NOTES_RUNES@,"},
		{"function questSheet/function send", "event notes submit", "if (isEv && questNotesLength(notesArea.value, rewardValues()) > @LIMITS.MAX_QUEST_NOTES_RUNES@) { notes.setError("},
		{"function questSheet", "points min", "const points = field('Stars', input({ type: 'number', inputMode: 'numeric', min: @LIMITS.MIN_QUEST_POINTS@,"},
		{"function questSheet", "streak min", "const streak = field('Streak bonus (optional)', input({ type: 'number', inputMode: 'numeric', min: @LIMITS.MIN_QUEST_STREAK_BONUS@,"},
		{"function questSheet", "teamwork min", "const teamwork = field('Teamwork bonus', input({ type: 'number', inputMode: 'numeric', min: @LIMITS.MIN_TEAMWORK_BONUS@,"},
		{"function questSheet", "both ages min", "const ageIn = (v) => input({ type: 'number', inputMode: 'numeric', min: @LIMITS.MIN_QUEST_AGE@,"},
		{"function questSheet", "youngest age input", "const minIn = @ageIn(q?.min_age)@;"},
		{"function questSheet", "oldest age input", "const maxIn = @ageIn(q?.max_age)@;"},
		{"function questSheet/function send", "youngest age submit", "const lo = @ageOf(minIn)@;"},
		{"function questSheet/function send", "oldest age submit", "const hi = @ageOf(maxIn)@;"},
		{"function questSheet/function send", "both ages submit", "const age = inp.validity?.badInput ? undefined : parseAgeLimit(inp.value); return age !== null && age < @LIMITS.MIN_QUEST_AGE@ ? undefined : age;"},
		{"function rewardSheet/function send", "description submit", "const problem = textProblem(text, @LIMITS.MIN_REWARD_DESCRIPTION_RUNES, LIMITS.MAX_REWARD_DESCRIPTION_RUNES@,"},
		{"function rewardSheet", "cost min", "const cost = field('Costs (stars)', input({ type: 'number', inputMode: 'numeric', min: @LIMITS.MIN_REWARD_COST@,"},
		{"function starsSheet", "reason submit", "const problem = textProblem(why, @LIMITS.MIN_ADJUST_REASON_RUNES, LIMITS.MAX_ADJUST_REASON_RUNES@,"},
		{"function starsSheet", "amount range", "const amount = field('How many stars?', input({ type: 'number', inputMode: 'numeric', min: @LIMITS.MIN_ADJUST_POINTS_MAGNITUDE, max: LIMITS.MAX_ADJUST_POINTS_MAGNITUDE@,"},
		{"function starsSheet", "amount min submit", "if (!Number.isInteger(n) || n < @LIMITS.MIN_ADJUST_POINTS_MAGNITUDE@) { amount.setError("},
		{"function starsSheet", "amount max submit", "if (n > @LIMITS.MAX_ADJUST_POINTS_MAGNITUDE@) { amount.setError("},
		{"function vacationSheet", "start max", "const startIn = input({ type: 'date', value: today, min: today, max: @addDays(today, LIMITS.MAX_VACATION_LEAD_DAYS)@,"},
		{"function vacationSheet", "initial end date", "const endIn = input({ type: 'date', value: @addDays(today, Math.min(7, LIMITS.MAX_VACATION_DAYS) - 1)@,"},
		{"function vacationSheet/function sync", "end max", "endIn.max = @addDays(startIn.value, LIMITS.MAX_VACATION_DAYS - 1)@;"},
		{"function vacationSheet/function send", "start max submit", "if (startIn.value > @addDays(today, LIMITS.MAX_VACATION_LEAD_DAYS)@) { start.setError("},
		{"function vacationSheet/function send", "duration max submit", "if (tripDays(startIn.value, endIn.value) > @LIMITS.MAX_VACATION_DAYS@) { end.setError("},
	},
	"app/js/ui.js": {
		{"function pinPad", "PIN dot count", "Array.from({ length: @LIMITS.PIN_DIGITS@ }, () => h('span'))"},
		{"function pinPad", "PIN progress", "live.textContent = @`${pin.length} of ${LIMITS.PIN_DIGITS} digits`@;"},
		{"function pinPad", "PIN extra key cutoff", "if (checking || pin.length >= @LIMITS.PIN_DIGITS@) return;"},
		{"function pinPad", "PIN check threshold", "if (pin.length < @LIMITS.PIN_DIGITS@) return;"},
	},
	"static/js/household.js": {
		{"", "PIN ASCII pattern", "const PIN_RE = @new RegExp(`^[0-9]{${LIMITS.PIN_DIGITS}}$`)@;"},
		{"function checkPin", "PIN validation", "if (!@PIN_RE.test(pin)@) {"},
		{"function checkPin", "PIN error guidance", "fields: { [field]: @`must be exactly ${LIMITS.PIN_DIGITS} digits`@ }"},
		{"function pinForm", "PIN placeholder", "autocomplete: 'off', placeholder: @`${LIMITS.PIN_DIGITS} digits`@ }"},
		{"function pinForm", "PIN submit", "onSubmit: async (v) => { @checkPin(v.pin)@;"},
	},
	"static/js/family.js": {
		{"function renderFamily", "optional PIN label", "{ name: 'pin', label: @`PIN (optional, ${LIMITS.PIN_DIGITS} digits)`@, type: 'password'"},
		{"function renderFamily", "optional PIN submit", "if (v.pin !== '') { @checkPin(v.pin)@; body.pin = v.pin; }"},
	},
	"static/js/auth.js": {
		{"function getAuthConfig", "cached password minimum", "const min = @passwordMinimum(cfg)@;"},
		{"function authView", "register password policy", "const policy = @newPasswordPolicy(config)@;"},
		{"function authView", "register password minimum", "const min = @await policy.ready@;"},
		{"function authView", "register password submit", "if (!appRoot().contains($form)) return; @validateNewPassword(v.password, min, 'password')@;"},
		{"function resetPasswordView", "reset password policy", "const policy = @newPasswordPolicy(getAuthConfig())@;"},
		{"function resetPasswordView", "reset password minimum", "const min = @await policy.ready@;"},
		{"function resetPasswordView", "reset password submit", "if (!appRoot().contains($form)) return; @validateNewPassword(v.password, min, 'password')@;"},
	},
	"static/js/account.js": {
		{"function accountView", "change password policy", "const policy = @hasPassword ? newPasswordPolicy(config) : null@;"},
		{"function accountView", "change password minimum", "const min = @await policy.ready@;"},
		{"function accountView", "change password submit", "if (!root.contains($form)) return; @validateNewPassword(v.new_password, min, 'new_password')@;"},
	},
	"static/js/form-limits.js": {
		{"function passwordMinimum", "password config minimum", "const min = @cfg?.password_min_bytes@;"},
		{"function passwordMinimum", "password config floor", "return Number.isInteger(min) && min >= @LIMITS.PASSWORD_MIN_BYTES_FLOOR@ ? min : null;"},
		{"function newPasswordPolicy", "password live minimum", "const min = @passwordMinimum(cfg)@;"},
		{"function newPasswordPolicy", "password maximum hint", "const max = @LIMITS.PASSWORD_MAX_BYTES@;"},
		{"function newPasswordPolicy", "password default minimum hint", "hint.textContent = min === null ? @`Default minimum: ${LIMITS.PASSWORD_MIN_BYTES_FLOOR} bytes (this server may require more). Maximum: ${max} bytes.`@ :"},
		{"function newPasswordPolicy", "password live minimum hint", "hint.textContent = min === null ? `Default minimum: ${LIMITS.PASSWORD_MIN_BYTES_FLOOR} bytes (this server may require more). Maximum: ${max} bytes.` : @`Minimum: ${min} bytes. Maximum: ${max} bytes.`@ +"},
		{"function validateNewPassword", "password byte length", "const length = @new TextEncoder().encode(value).length@;"},
		{"function validateNewPassword", "password minimum validation", "const floor = @min ?? LIMITS.PASSWORD_MIN_BYTES_FLOOR@;"},
		{"function validateNewPassword", "password maximum validation", "const max = @LIMITS.PASSWORD_MAX_BYTES@;"},
		{"function validateNewPassword", "password minimum check", "if (length < @floor@) message ="},
		{"function validateNewPassword", "password maximum check", "if (length > @max@) message ="},
	},
	"app/js/tools.js": {
		{"function wordOfTheDayTool", "points min", "const points = field('Stars', input({ type: 'number', inputMode: 'numeric', min: @LIMITS.MIN_WORD_OF_THE_DAY_POINTS@,"},
		{"function wordOfTheDayTool", "streak min", "const streak = field('Streak bonus', input({ type: 'number', inputMode: 'numeric', min: @LIMITS.MIN_WORD_OF_THE_DAY_STREAK_BONUS@,"},
	},
}

var devFormLimitMirrors = []formLimitSite{
	{"const adjustPointsForm =", "points min", "const $points = el('input', { type: 'number', name: 'points', min: @MIN_ADJUST_POINTS_MAGNITUDE@,"},
	{"const adjustPointsForm =", "reason maxlength", "const $reason = el('input', { type: 'text', name: 'reason', maxlength: @MAX_ADJUST_REASON_RUNES@,"},
}

// These length attributes are intentionally not part of this Go contract.
// Bind each exception to one unique field initializer; a second copy is not
// exempt. The dev reason field is exempt only after its mirror check passes.
var formLengthExceptions = map[string][]formLimitSite{
	"app/js/tools.js": {
		{"function worksheetTool", "worksheet title (client-only)", "const titleIn = input({ value: state.title, @maxLength: 60@, placeholder: 'Math practice' });"},
	},
}

func readBrowserFormLimits(t *testing.T) map[string]int {
	t.Helper()
	module, err := fs.ReadFile(App(false), apiFieldModule)
	if err != nil {
		t.Fatal(err)
	}
	_, value, found := strings.Cut(string(module), "\nexport const LIMITS = ")
	var limits map[string]int
	dec := json.NewDecoder(strings.NewReader(value))
	if err := dec.Decode(&limits); err != nil || !found || len(limits) == 0 || !strings.HasPrefix(strings.TrimSpace(value[dec.InputOffset():]), ";") {
		t.Fatalf("app/%s: expected a nonempty LIMITS object followed by a semicolon (decode error: %v)", apiFieldModule, err)
	}
	return limits
}

func formLimitTokens(src string) []string {
	return browserAPIFieldTokenText(src, browserCatchTokens(src))
}

// -1 means missing or ambiguous. Neither case licenses a bound or exception.
func uniqueFormLimitMatch(tokens, pattern []string) int {
	match := -1
	for i := 0; i+len(pattern) <= len(tokens); i++ {
		if slices.Equal(tokens[i:i+len(pattern)], pattern) {
			if match >= 0 {
				return -1
			}
			match = i
		}
	}
	return match
}

// Narrow a site to its named function (and named nested callback if given).
// The dev fieldset is a const arrow; both forms start with a parameter list.
func formLimitScope(scope string, tokens []catchToken, text []string) (lo, hi int, ok bool) {
	lo, hi = 0, len(tokens)
	if scope == "" {
		return lo, hi, true
	}
	for _, part := range strings.Split(scope, "/") {
		pattern := formLimitTokens(part + " (")
		i := uniqueFormLimitMatch(text[lo:hi], pattern)
		if i < 0 {
			return lo, hi, false
		}
		params := catchGroupEnd(tokens, lo+i+len(pattern)-1)
		if params < 0 || params+1 >= hi {
			return lo, hi, false
		}
		body := params + 1
		if tokens[body].kind == "=>" {
			body++
		}
		if body >= hi || tokens[body].kind != "{" {
			return lo, hi, false
		}
		end := catchGroupEnd(tokens, body)
		if end < 0 || end >= hi {
			return lo, hi, false
		}
		lo, hi = body+1, end
	}
	return lo, hi, true
}

func browserFormLimitProblems(file, src string, limits map[string]int) []string {
	tokens := browserCatchTokens(src)
	text := browserAPIFieldTokenText(src, tokens)
	var problems []string
	problem := func(at int, message string) {
		offset := 0
		if at < len(tokens) {
			offset = tokens[at].start
		}
		line, col := browserCatchLocation(src[:offset])
		problems = append(problems, fmt.Sprintf("%s:%d:%d: %s", file, line, col, message))
	}
	allowed := make(map[int]bool)
	check := func(site formLimitSite, mirror, exception bool) {
		before, bound, _ := strings.Cut(site.expression, "@")
		bound, after, _ := strings.Cut(bound, "@")
		var source string
		if mirror {
			value, ok := limits[bound]
			if !ok {
				problem(0, "missing generated LIMITS."+bound+" for dev "+site.field)
				return
			}
			source = " (generated LIMITS." + bound + ")"
			bound = "'" + strconv.Itoa(value) + "'"
		}
		lo, hi, scoped := formLimitScope(site.form, tokens, text)
		prefix := formLimitTokens(before)
		start := uniqueFormLimitMatch(text[lo:hi], prefix)
		at := lo
		if start >= 0 {
			at += start + len(prefix)
		}
		expected := formLimitTokens(bound + after)
		if !scoped || start < 0 || at+len(expected) > hi || !slices.Equal(text[at:at+len(expected)], expected) {
			if !exception { // A removed exception is fine; a new literal is not.
				problem(at, fmt.Sprintf("%s %s: expected %s%s", site.form, site.field, bound, source))
			}
			return
		}
		if mirror || exception {
			for i := lo + start; i < at+len(expected); i++ {
				allowed[i] = true
			}
		}
	}
	for _, site := range formLimitSites[file] {
		check(site, false, false)
	}
	if file == "static/js/family.js" {
		for _, site := range devFormLimitMirrors {
			check(site, true, false)
		}
	}
	for _, site := range formLengthExceptions[file] {
		check(site, false, true)
	}
	switch file {
	case "app/js/auth.js", "app/js/form-limits.js", "app/js/grownups.js", "app/js/ui.js", "app/js/tools.js",
		"static/js/family.js", "static/js/form-limits.js", "static/js/household.js":
		checkFormLimitImport(text, "LIMITS", "./contract.gen.js", func(i int) bool {
			if i+2 >= len(text) || text[i+1] != "." {
				return false
			}
			_, ok := limits[text[i+2]]
			if !ok {
				problem(i, "undeclared LIMITS."+text[i+2])
			}
			return true
		}, problem)
	}
	checkHelpers := func(names ...string) {
		for _, name := range names {
			checkFormLimitImport(text, name, "./form-limits.js", func(i int) bool {
				return i+1 < len(text) && text[i+1] == "(" && (i == 0 || text[i-1] != "function")
			}, problem, names...)
		}
	}
	switch file {
	case "app/js/auth.js":
		checkHelpers("textProblem")
		checkHelpers("passwordGuidance", "passwordProblem")
	case "app/js/grownups.js":
		checkHelpers("textProblem")
	case "static/js/auth.js":
		checkHelpers("newPasswordPolicy", "passwordMinimum", "validateNewPassword")
	case "static/js/account.js":
		checkHelpers("newPasswordPolicy", "validateNewPassword")
	case "static/js/family.js":
		checkFormLimitImport(text, "checkPin", "./household.js", func(i int) bool {
			return i+1 < len(text) && text[i+1] == "(" && (i == 0 || text[i-1] != "function")
		}, problem, "adminPinLocked", "adminRequest", "checkPin", "clearAdminPin", "confirmClick", "isAdminPinError", "managementUnlocked", "pinFailure", "pinForm", "unlockAdmin")
	}
	for i := range text {
		if !allowed[i] && directFormLengthLiteral(text, i) {
			problem(i, "unclassified form-length literal for "+text[i])
		}
	}
	return problems
}

// Reserve imported names in the guarded modules. A bare occurrence other
// than the exact named import or covered read/call would allow a local
// declaration, parameter, destructuring alias, or reassignment to mask it.
func checkFormLimitImport(text []string, name, module string, use func(int) bool, problem func(int, string), group ...string) {
	if len(group) == 0 {
		group = []string{name}
	}
	pattern := formLimitTokens("import { " + strings.Join(group, ", ") + " } from '" + module + "';")
	start := uniqueFormLimitMatch(text, pattern)
	if start < 0 {
		problem(0, "expected named import of "+name+" from "+module)
		return
	}
	for i, word := range text {
		if word == name && (i < start || i >= start+len(pattern)) && ((i > 0 && text[i-1] == ".") || !use(i)) {
			problem(i, "unexpected "+name+" binding or use; use the generated import directly")
		}
	}
}

func directFormLengthLiteral(text []string, i int) bool {
	switch strings.ToLower(strings.Trim(text[i], `"'`)) {
	case "minlength", "maxlength":
	default:
		return false
	}
	if i == 0 || i+2 >= len(text) {
		return false
	}
	var value int
	switch {
	case (text[i-1] == "{" || text[i-1] == ",") && text[i+1] == ":":
		value = i + 2 // input({ maxLength: 50 }), attrs: { 'maxlength': '50' }
	case text[i-1] == "." && text[i+1] == "=":
		value = i + 2
	case i+3 < len(text) && text[i-1] == "[" && text[i+1] == "]" && text[i+2] == "=":
		value = i + 3
	case i >= 2 && text[i-2] == "setAttribute" && text[i-1] == "(" && text[i+1] == ",":
		value = i + 2
	default:
		return false
	}
	// Allow common punctuation around a direct value and also recognize the
	// literal branches of the client's `isSignup ? 8 : undefined` form.
	for j := value; j < len(text); j++ {
		switch text[j] {
		case "(", "+", "-", ".", "?", ":":
			continue
		}
		if number := strings.Trim(text[j], `"'`); number != "" && browserNumberToken.FindString(number) == number {
			return true
		}
		if j+1 >= len(text) || (text[j+1] != "?" && text[j+1] != ":") {
			return false
		}
	}
	return false
}

func devLimitAttr(attribute string, value int) string {
	return attribute + ": '" + strconv.Itoa(value) + "'"
}

func TestBrowserFormLimitsRejectDrift(t *testing.T) {
	limits := readBrowserFormLimits(t)
	grownups := readApp(t, "js/grownups.js")
	tools := readApp(t, "js/tools.js")
	dev := readStatic(t, "js/family.js")
	auth := readApp(t, "js/auth.js")
	appPolicy := readApp(t, "js/form-limits.js")
	ui := readApp(t, "js/ui.js")
	devAuth := readStatic(t, "js/auth.js")
	devAccount := readStatic(t, "js/account.js")
	devPolicy := readStatic(t, "js/form-limits.js")
	devHousehold := readStatic(t, "js/household.js")
	pin := strconv.Itoa(limits["PIN_DIGITS"])
	min := strconv.Itoa(limits["PASSWORD_MIN_BYTES_FLOOR"])
	max := strconv.Itoa(limits["PASSWORD_MAX_BYTES"])
	// Change the active site in the shipped source, retaining any other
	// uses of the same key (for example in vacation controls and error copy).
	for _, tc := range []struct {
		name, file, src, before, after, want string
	}{
		{"old signup length exception", "app/js/auth.js", auth, "'current-password', required: true }));", "'current-password', required: true, minLength: isSignup ? " + min + " : undefined, maxLength: " + max + " }));", "unclassified form-length literal for minLength"},
		{"old reset length exception", "app/js/auth.js", auth, "autocomplete: 'new-password', required: true }));", "autocomplete: 'new-password', required: true, minLength: " + min + ", maxLength: " + max + " }));", "unclassified form-length literal for minLength"},
		{"app signup minimum literal", "app/js/auth.js", auth, "if (policy) {\n      const problem = passwordProblem(credential, await policy.ready)", "if (policy) {\n      const problem = passwordProblem(credential, " + min + ")", "signup password submit:"},
		{"app reset minimum literal", "app/js/auth.js", auth, "const credential = password.querySelector('input').value;\n    const problem = passwordProblem(credential, await policy.ready)", "const credential = password.querySelector('input').value;\n    const problem = passwordProblem(credential, " + min + ")", "reset password submit:"},
		{"app password floor literal", "app/js/form-limits.js", appPolicy, "min ?? LIMITS.PASSWORD_MIN_BYTES_FLOOR", "min ?? " + min, "password minimum validation:"},
		{"app password maximum literal", "app/js/form-limits.js", appPolicy, "const max = LIMITS.PASSWORD_MAX_BYTES;\n  if (floor", "const max = " + max + ";\n  if (floor", "password maximum validation:"},
		{"dev register minimum literal", "static/js/auth.js", devAuth, "        const min = await policy.ready;", "        const min = " + min + ";", "register password minimum:"},
		{"dev reset minimum literal", "static/js/auth.js", devAuth, "      const min = await policy.ready;\n      if", "      const min = " + min + ";\n      if", "reset password minimum:"},
		{"dev change password minimum literal", "static/js/account.js", devAccount, "const min = await policy.ready;", "const min = " + min + ";", "change password minimum:"},
		{"dev password maximum literal", "static/js/form-limits.js", devPolicy, "const max = LIMITS.PASSWORD_MAX_BYTES;\n  let message", "const max = " + max + ";\n  let message", "password maximum validation:"},
		{"dev helper shadow", "static/js/account.js", devAccount, "submit: 'Change password',\n          onSubmit: async (v, $form) => {", "submit: 'Change password',\n          onSubmit: async (v, $form) => {\n            const validateNewPassword = () => {};", "unexpected validateNewPassword binding"},
		{"old PIN length exception", "app/js/grownups.js", grownups, "maxLength: LIMITS.PIN_DIGITS", "maxLength: " + pin, "PIN maxlength:"},
		{"app PIN pattern literal", "app/js/grownups.js", grownups, "const pinPattern = `[0-9]{${LIMITS.PIN_DIGITS}}`;", "const pinPattern = '[0-9]{" + pin + "}';", "PIN ASCII pattern:"},
		{"pad dots literal", "app/js/ui.js", ui, "length: LIMITS.PIN_DIGITS", "length: " + pin, "PIN dot count:"},
		{"pad threshold literal", "app/js/ui.js", ui, "pin.length < LIMITS.PIN_DIGITS", "pin.length < " + pin, "PIN check threshold:"},
		{"pad progress literal", "app/js/ui.js", ui, "${pin.length} of ${LIMITS.PIN_DIGITS} digits", "${pin.length} of " + pin + " digits", "PIN progress:"},
		{"dev PIN regex literal", "static/js/household.js", devHousehold, "new RegExp(`^[0-9]{${LIMITS.PIN_DIGITS}}$`)", "/^[0-9]{" + pin + "}$/", "PIN ASCII pattern:"},
		{"dev PIN label literal", "static/js/family.js", dev, "`PIN (optional, ${LIMITS.PIN_DIGITS} digits)`", "'PIN (optional, " + pin + " digits)'", "optional PIN label:"},
		{"PIN limits import alias", "app/js/ui.js", ui, "import { LIMITS } from './contract.gen.js';", "import { LIMITS as generated } from './contract.gen.js';\nconst LIMITS = generated;", "expected named import of LIMITS"},
		{"PIN limits import shadow", "app/js/ui.js", ui, "export function pinPad({ title, subtitle, hero, theme = '', check }) {", "export function pinPad({ title, subtitle, hero, theme = '', check }) {\n  const LIMITS = { PIN_DIGITS: " + pin + " };", "unexpected LIMITS binding"},
		{"event notes literal", "app/js/grownups.js", grownups, "rewardValues()) > LIMITS.MAX_QUEST_NOTES_RUNES", "rewardValues()) > " + strconv.Itoa(limits["MAX_QUEST_NOTES_RUNES"]), "event notes submit: expected LIMITS.MAX_QUEST_NOTES_RUNES"},
		{"plain notes literal", "app/js/grownups.js", grownups, "LIMITS.MIN_QUEST_NOTES_RUNES, LIMITS.MAX_QUEST_NOTES_RUNES", "LIMITS.MIN_QUEST_NOTES_RUNES, " + strconv.Itoa(limits["MAX_QUEST_NOTES_RUNES"]), "plain notes submit:"},
		{"numeric minimum literal", "app/js/grownups.js", grownups, "min: LIMITS.MIN_QUEST_POINTS", "min: " + strconv.Itoa(limits["MIN_QUEST_POINTS"]), "points min: expected LIMITS.MIN_QUEST_POINTS"},
		{"numeric expression", "app/js/grownups.js", grownups, "min: LIMITS.MIN_QUEST_POINTS", "min: LIMITS.MIN_QUEST_POINTS + 1", "points min:"},
		{"wrong equal-valued key", "app/js/tools.js", tools, "min: LIMITS.MIN_WORD_OF_THE_DAY_STREAK_BONUS", "min: LIMITS.MIN_WORD_OF_THE_DAY_POINTS", "streak min: expected LIMITS.MIN_WORD_OF_THE_DAY_STREAK_BONUS"},
		{"vacation lead render literal", "app/js/grownups.js", grownups, "max: addDays(today, LIMITS.MAX_VACATION_LEAD_DAYS)", "max: addDays(today, " + strconv.Itoa(limits["MAX_VACATION_LEAD_DAYS"]) + ")", "start max:"},
		{"vacation lead submit literal", "app/js/grownups.js", grownups, "startIn.value > addDays(today, LIMITS.MAX_VACATION_LEAD_DAYS)", "startIn.value > addDays(today, " + strconv.Itoa(limits["MAX_VACATION_LEAD_DAYS"]) + ")", "start max submit:"},
		{"vacation span render literal", "app/js/grownups.js", grownups, "endIn.max = addDays(startIn.value, LIMITS.MAX_VACATION_DAYS - 1)", "endIn.max = addDays(startIn.value, " + strconv.Itoa(limits["MAX_VACATION_DAYS"]-1) + ")", "end max:"},
		{"vacation span submit literal", "app/js/grownups.js", grownups, "endIn.value) > LIMITS.MAX_VACATION_DAYS", "endIn.value) > " + strconv.Itoa(limits["MAX_VACATION_DAYS"]), "duration max submit:"},
		{"wrong import", "app/js/grownups.js", grownups, "import { LIMITS } from './contract.gen.js';", "import { LIMITS } from './elsewhere.js';", "expected named import of LIMITS from ./contract.gen.js"},
		{"missing import", "app/js/grownups.js", grownups, "import { LIMITS } from './contract.gen.js';", "// import removed", "expected named import of LIMITS"},
		{"shadowed import", "app/js/grownups.js", grownups, "function questSheet(q, ctx) {", "function questSheet(q, ctx) {\n const LIMITS = { MIN_QUEST_POINTS: 0 };", "unexpected LIMITS binding"},
		{"destructured parameter shadows import", "app/js/grownups.js", grownups, "function questSheet(q, ctx) {", "function questSheet(q, { LIMITS }) {", "unexpected LIMITS binding"},
		{"dev points min", "static/js/family.js", dev, devLimitAttr("name: 'points', min", limits["MIN_ADJUST_POINTS_MAGNITUDE"]), devLimitAttr("name: 'points', min", limits["MIN_ADJUST_POINTS_MAGNITUDE"]+1), "adjustPointsForm = points min:"},
		{"dev reason cap", "static/js/family.js", dev, devLimitAttr("name: 'reason', maxlength", limits["MAX_ADJUST_REASON_RUNES"]), devLimitAttr("name: 'reason', maxlength", limits["MAX_ADJUST_REASON_RUNES"]+1), "adjustPointsForm = reason maxlength:"},
		{"new app length with existing exception's value", "app/js/tools.js", tools, "const rows = state.settings.map", "const other = input({ maxLength: 60 });\n  const rows = state.settings.map", "unclassified form-length literal"},
		{"new dev length", "static/js/family.js", dev, "name: 'direction', value: 'add'", "name: 'direction', value: 'add', 'minlength': '4'", "unclassified form-length literal"},
		{"duplicated exception", "app/js/tools.js", tools, "const titleIn = input({ value: state.title, maxLength: 60, placeholder: 'Math practice' });", "{ const titleIn = input({ value: state.title, maxLength: 60, placeholder: 'Math practice' }); }\n  const titleIn = input({ value: state.title, maxLength: 60, placeholder: 'Math practice' });", "unclassified form-length literal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if problems := browserFormLimitProblems(tc.file, tc.src, limits); len(problems) != 0 {
				t.Fatalf("unmodified source must pass the guard: %v", problems)
			}
			if strings.Count(tc.src, tc.before) != 1 {
				t.Fatalf("mutation must identify one shipped site: %q", tc.before)
			}
			changed := strings.Replace(tc.src, tc.before, tc.after, 1)
			got := strings.Join(browserFormLimitProblems(tc.file, changed, limits), "\n")
			if !strings.Contains(got, tc.want) || !strings.HasPrefix(got, tc.file+":") {
				t.Errorf("expected %q in a diagnostic for %s, got %q", tc.want, tc.file, got)
			}
		})
	}
}

func TestBrowserFormLimitsLiteralSites(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{`input({ maxlength: 4 })`, true},
		{`input({ maxLength: 1e2 })`, true},
		{`input({ maxLength: 1e+2 })`, true},
		{`input({ maxLength: 1e-2 })`, true},
		{`input({ maxLength: 1.5E+2 })`, true},
		{`input({ maxLength: .5e+2 })`, true},
		{`input({ maxLength: 0x1e + delta })`, true},
		{`input({ maxLength: '1e+2' })`, true},
		{`input({ "maxLength": "50" })`, true},
		{`input({ attrs: { 'minlength': '4' } })`, true},
		{`input({ minLength: isSignup ? 8 : undefined })`, true},
		{`input({ minLength: isSignup ? undefined : 8 })`, true},
		{`node.maxLength = (-1);`, true},
		{`node['maxLength'] = '4';`, true},
		{`node.setAttribute('maxlength', '50');`, true},
		{`input({ maxLength: LIMITS.MAX_DISPLAY_NAME_RUNES })`, false},
		{`input({ min: 0, max: 999 })`, false},
		{`// input({ maxLength: 4 })`, false},
		{`"input({ maxLength: 4 })"`, false},
	} {
		t.Run(tc.src, func(t *testing.T) {
			got := browserFormLimitProblems("static/js/planted.js", tc.src, nil)
			if (len(got) != 0) != tc.want {
				t.Errorf("want diagnostic = %t, got %v", tc.want, got)
			}
		})
	}
}

func TestBrowserFormLimits(t *testing.T) {
	limits := readBrowserFormLimits(t)
	for _, client := range []struct {
		name string
		root fs.FS
	}{{"app", App(false)}, {"static", Static(false)}} {
		t.Run(client.name, func(t *testing.T) {
			problems, err := browserFormLimitProblemsInFS(client.name, client.root, limits)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range problems {
				t.Error(p)
			}
		})
	}
}

// browserFormLimitProblemsInFS checks every file under root's js/ tree that is
// served as JavaScript, naming each file name+"/"+path.
func browserFormLimitProblemsInFS(name string, root fs.FS, limits map[string]int) ([]string, error) {
	files, err := servedJSFiles(root, "js")
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	var problems []string
	for _, p := range paths {
		problems = append(problems, browserFormLimitProblems(name+"/"+p, files[p], limits)...)
	}
	return problems, nil
}

func TestBrowserFormLimitsServedAsJS(t *testing.T) {
	root := fstest.MapFS{
		"js/planted.mjs": {Data: []byte(`input({ maxLength: 50 })`)},
		"js/notes.txt":   {Data: []byte(`input({ maxLength: 50 })`)},
		// The generated contract is scanned like any module (claim 3.6).
		"js/contract.gen.js": {Data: []byte(`input({ minLength: 7 })`)},
	}
	got, err := browserFormLimitProblemsInFS("static", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 ||
		!strings.HasPrefix(got[0], "static/js/contract.gen.js:") ||
		!strings.HasPrefix(got[1], "static/js/planted.mjs:") {
		t.Errorf("problems = %v, want one under static/js/contract.gen.js and one under static/js/planted.mjs", got)
	}
}
