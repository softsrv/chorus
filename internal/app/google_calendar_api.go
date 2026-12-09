package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// ── Calendar API access ───────────────────────────────────────────────────────
//
// QuestParty reads the calendar list (to pick a family calendar), events.list and
// events.get (to show and tag entries). Its one write is patchEventSummary: a
// PATCH whose body carries only the entry's summary, so start, end, location,
// description and attendees are never sent. There is deliberately no insert,
// delete, move, quickAdd or full-body update.

const (
	// calendarAPIPageSize and calendarAPIMaxPages bound one listing.
	calendarAPIPageSize = 250
	calendarAPIMaxPages = 10
)

// googleRateLimited reports whether a Calendar API error body names a rate
// limit or quota reason. Only the reason codes are read; the body is never passed on.
func googleRateLimited(body io.Reader) bool {
	var out struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&out); err != nil {
		return false
	}
	for _, e := range out.Error.Errors {
		switch e.Reason {
		// Google's usageLimits family: per-user and per-project rate limits
		// and the daily / project quota. All are temporary; none means the
		// token or the calendar is refused.
		case "rateLimitExceeded", "userRateLimitExceeded", "dailyLimitExceeded", "quotaExceeded":
			return true
		}
	}
	return false
}

// apiGet sends one authorized GET to the Calendar API and decodes the JSON
// answer into out.
func (g *GoogleCalendar) apiGet(ctx context.Context, token, path string, query url.Values, out any) error {
	return g.apiDo(ctx, http.MethodGet, token, path, query, nil, out)
}

// apiDo sends one authorized request to the Calendar API, with body (when
// non-nil) as its JSON payload, and decodes a 2xx JSON answer into out. A
// non-2xx answer is a *googleAPIError carrying only the status and, for a
// 403, whether Google's reason was a rate limit; Google's text is never read
// into an error.
func (g *GoogleCalendar) apiDo(ctx context.Context, method, token, path string, query url.Values, body, out any) error {
	target := g.apiURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode calendar request: %w", err)
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return fmt.Errorf("build calendar request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client.Do(req)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "google calendar: api request failed", slog.Any("error", err))
		return errGoogleUnavailable
	}
	defer closeGoogleResponse(ctx, resp.Body, "calendar API")
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		apiErr := &googleAPIError{status: resp.StatusCode}
		if resp.StatusCode == http.StatusForbidden {
			apiErr.rateLimited = googleRateLimited(resp.Body)
		}
		return apiErr
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out); err != nil {
		return fmt.Errorf("decode calendar response: %w", err)
	}
	return nil
}

// eventPath is the Calendar API path of one entry of calendarID.
func eventPath(calendarID, eventID string) string {
	return "/calendars/" + url.PathEscape(calendarID) + "/events/" + url.PathEscape(eventID)
}

// calendarAccessRole returns the token owner's accessRole on calendarID
// (owner, writer, reader or freeBusyReader), from their calendar list. A
// refusal comes back as a *calendarLookupError.
func (g *GoogleCalendar) calendarAccessRole(ctx context.Context, token, calendarID string) (string, error) {
	var out struct {
		AccessRole string `json:"accessRole"`
	}
	if err := g.apiGet(ctx, token, "/users/me/calendarList/"+url.PathEscape(calendarID), nil, &out); err != nil {
		return "", &calendarLookupError{err: err}
	}
	return out.AccessRole, nil
}

// getEvent reads one entry of calendarID: its current title and whether the
// token's owner may edit it.
func (g *GoogleCalendar) getEvent(ctx context.Context, token, calendarID, eventID string) (GoogleEntry, error) {
	role, err := g.calendarAccessRole(ctx, token, calendarID)
	if err != nil {
		return GoogleEntry{}, err
	}
	var it struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Summary string `json:"summary"`
		Locked  bool   `json:"locked"`
	}
	if err := g.apiGet(ctx, token, eventPath(calendarID, eventID), nil, &it); err != nil {
		return GoogleEntry{}, err
	}
	if it.Status == "cancelled" {
		return GoogleEntry{}, &googleAPIError{status: http.StatusGone}
	}
	return GoogleEntry{ID: it.ID, Title: it.Summary, Editable: canEditEntry(role, it.Locked)}, nil
}

// eventSummaryPatch is the whole body of a tag change: only the summary.
type eventSummaryPatch struct {
	Summary string `json:"summary"`
}

// patchEventSummary changes only the title of one entry and returns the title
// Google stored.
func (g *GoogleCalendar) patchEventSummary(ctx context.Context, token, calendarID, eventID, summary string) (string, error) {
	var out struct {
		Summary string `json:"summary"`
	}
	if err := g.apiDo(ctx, http.MethodPatch, token, eventPath(calendarID, eventID), nil, eventSummaryPatch{Summary: summary}, &out); err != nil {
		return "", err
	}
	return out.Summary, nil
}

// listCalendars returns the calendars on the token owner's calendar list.
func (g *GoogleCalendar) listCalendars(ctx context.Context, token string) ([]GoogleCalendarInfo, error) {
	out := []GoogleCalendarInfo{}
	pageToken := ""
	for range calendarAPIMaxPages {
		q := url.Values{"maxResults": {strconv.Itoa(calendarAPIPageSize)}}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		var page struct {
			Items []struct {
				ID              string `json:"id"`
				Summary         string `json:"summary"`
				SummaryOverride string `json:"summaryOverride"`
				Primary         bool   `json:"primary"`
			} `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := g.apiGet(ctx, token, "/users/me/calendarList", q, &page); err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			if it.ID == "" {
				continue
			}
			name := it.SummaryOverride
			if name == "" {
				name = it.Summary
			}
			out = append(out, GoogleCalendarInfo{ID: it.ID, Name: name, Primary: it.Primary})
		}
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}
	return out, nil
}

// listEvents returns the entries of calendarID overlapping [from, to), with
// recurring entries expanded into their occurrences. The calendar id always
// comes from the caller; there is no default calendar.
func (g *GoogleCalendar) listEvents(ctx context.Context, token, calendarID string, from, to time.Time) ([]GoogleEntry, error) {
	out := []GoogleEntry{}
	path := "/calendars/" + url.PathEscape(calendarID) + "/events"
	pageToken := ""
	for range calendarAPIMaxPages {
		q := url.Values{
			"timeMin":      {from.UTC().Format(time.RFC3339)},
			"timeMax":      {to.UTC().Format(time.RFC3339)},
			"singleEvents": {"true"},
			"orderBy":      {"startTime"},
			"maxResults":   {strconv.Itoa(calendarAPIPageSize)},
		}
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		var page struct {
			AccessRole string `json:"accessRole"`
			Items      []struct {
				ID       string     `json:"id"`
				Status   string     `json:"status"`
				Summary  string     `json:"summary"`
				Location string     `json:"location"`
				Locked   bool       `json:"locked"`
				Start    googleWhen `json:"start"`
				End      googleWhen `json:"end"`
			} `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := g.apiGet(ctx, token, path, q, &page); err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			if it.Status == "cancelled" {
				continue
			}
			e := GoogleEntry{ID: it.ID, Title: it.Summary, Location: it.Location, Editable: canEditEntry(page.AccessRole, it.Locked)}
			if it.Start.Date != "" {
				e.AllDay = true
				e.Start, e.End = it.Start.Date, it.End.Date
			} else {
				e.Start, e.End = it.Start.DateTime, it.End.DateTime
			}
			out = append(out, e)
		}
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}
	return out, nil
}

// googleWhen is an event start or end: date for all-day entries, dateTime
// otherwise.
type googleWhen struct {
	Date     string `json:"date"`
	DateTime string `json:"dateTime"`
}
