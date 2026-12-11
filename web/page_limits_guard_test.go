package web

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

type questPageSite struct {
	scope, name, call string
}

var questPageSites = map[string][]questPageSite{
	"app/js/grownups.js": {
		{"function allQuests", "grown-ups initial quest page", "api('GET', hpath(`/quests?limit=${LIMITS.MAX_PAGE_SIZE}`))"},
		{"function allQuests", "grown-ups continuation quest page", "api('GET', hpath(`/quests?limit=${LIMITS.MAX_PAGE_SIZE}&offset=${next}`))"},
	},
	"app/js/member.js": {
		{"function memberView/const readQuests = async", "member quest page", "api('GET', `/households/${hid}/quests?limit=${LIMITS.MAX_PAGE_SIZE}${offset ? `&offset=${offset}` : ''}`)"},
	},
	"static/js/quests.js": {
		{"function questsTab", "dev initial quest page", "api('GET', `/households/${h.id}/quests?limit=${MAX_PAGE_SIZE}`)"},
		{"function loadCombosData", "dev continuation quest page", "api('GET', `/households/${h.id}/quests?limit=${MAX_PAGE_SIZE}&offset=${next}`)"},
		// The notice names the same cap the reads above request.
		{"function manageQuestsCard", "dev quest page cap notice", "el('p', { class: 'text-xs opacity-60', text: `Showing the first ${MAX_PAGE_SIZE}.` })"},
	},
	"static/js/family.js": {
		{"function renderFamily/const showMember = async", "dev schedule options quest page", "adminRequest('GET', `/households/${h.id}/quests?limit=${MAX_PAGE_SIZE}`)"},
	},
}

const devPageMirrorFile = "static/js/household.js"

func checkQuestPageLimits(file, src string, tokens []catchToken, text []string, limits map[string]int, problem func(int, string)) {
	sites := questPageSites[file]
	if len(sites) == 0 && file != devPageMirrorFile {
		return
	}
	const name = "MAX_PAGE_SIZE"
	uses := make(map[int]bool)
	for _, site := range sites {
		lo, hi, scoped := formLimitScope(site.scope, tokens, text)
		pattern := formLimitTokens(site.call)
		start := uniqueFormLimitMatch(text[lo:hi], pattern)
		// The tokenizer omits template text. Compare the source span as well
		// so extra query text (including a second limit) cannot pass.
		if !scoped || start < 0 || src[tokens[lo+start].start:tokens[lo+start+len(pattern)-1].end] != site.call {
			problem(lo, site.name+": expected "+site.call)
			continue
		}
		for i, word := range pattern {
			if word == name {
				uses[lo+start+i] = true
			}
		}
	}
	if file == devPageMirrorFile {
		value, ok := limits[name]
		declaration := fmt.Sprintf("export const %s = %d;", name, value)
		start := uniqueFormLimitMatch(text, formLimitTokens(declaration))
		if !ok || start < 0 {
			problem(0, "dev quest cap mirror: expected "+declaration+" from generated LIMITS."+name)
		} else {
			uses[start+2] = true
		}
	}
	if strings.HasPrefix(file, "static/") && file != devPageMirrorFile {
		checkFormLimitImport(text, name, "./household.js", func(i int) bool { return uses[i] }, problem)
		return
	}
	for i, word := range text {
		if word == name && !uses[i] {
			problem(i, "unexpected "+name+" binding or use")
		}
	}
}

func TestBrowserFormLimitsRejectQuestPageDrift(t *testing.T) {
	limits := readBrowserFormLimits(t)
	capText := strconv.Itoa(limits["MAX_PAGE_SIZE"])
	mutate := func(file, src, before, after, want string) {
		t.Helper()
		if strings.Count(src, before) != 1 || before == after {
			t.Fatalf("mutation must change exactly one shipped site: %q", before)
		}
		changed := strings.Replace(src, before, after, 1)
		if got := strings.Join(browserFormLimitProblems(file, changed, limits), "\n"); !strings.Contains(got, want) {
			t.Errorf("expected %q, got %q", want, got)
		}
	}
	for file, sites := range questPageSites {
		client, path, _ := strings.Cut(file, "/")
		read, binding := readApp, "${LIMITS.MAX_PAGE_SIZE}"
		if client == "static" {
			read, binding = readStatic, "${MAX_PAGE_SIZE}"
		}
		src := read(t, path)
		for _, site := range sites {
			t.Run(site.name, func(t *testing.T) {
				for _, replacement := range []string{capText, "${otherCap}", binding + "&limit=" + capText} {
					mutate(file, src, site.call, strings.Replace(site.call, binding, replacement, 1), site.name+": expected ")
				}
			})
		}
	}
	t.Run("dev mirror", func(t *testing.T) {
		src := readStatic(t, "js/household.js")
		before := "export const MAX_PAGE_SIZE = " + capText + ";"
		after := fmt.Sprintf("export const MAX_PAGE_SIZE = %d;", limits["MAX_PAGE_SIZE"]+1)
		mutate(devPageMirrorFile, src, before, after, "dev quest cap mirror: expected ")
		mutate(devPageMirrorFile, src, before, before+"\n"+before, "dev quest cap mirror: expected ")
	})
}
