package handlers

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/http/respond"
)

type wordOfTheDayServicer interface {
	WordOfTheDay(ctx context.Context, userID, householdID uuid.UUID, adminPin string) (app.WordOfTheDaySettings, error)
	SetWordOfTheDay(ctx context.Context, userID, householdID uuid.UUID, in app.WordOfTheDayInput, adminPin string) (app.WordOfTheDaySettings, error)
}

// WordOfTheDayHandler serves /api/v1/households/{householdID}/word-of-the-day:
// the household's Word of the Day settings. Both routes are admin-only and
// carry the admin PIN in X-Admin-PIN once one is set.
type WordOfTheDayHandler struct {
	svc wordOfTheDayServicer
}

// NewWordOfTheDayHandler constructs a WordOfTheDayHandler.
func NewWordOfTheDayHandler(svc wordOfTheDayServicer) *WordOfTheDayHandler {
	return &WordOfTheDayHandler{svc: svc}
}

// wordOfTheDayRequest is a full replacement of the settings (PUT). points
// and streak_bonus stay raw so a wrong-typed value is a field error; absent
// is 0. With enabled false the other fields are ignored.
type wordOfTheDayRequest struct {
	Enabled     bool            `json:"enabled"`
	MemberIDs   []uuid.UUID     `json:"member_ids"`
	Points      json.RawMessage `json:"points"`
	StreakBonus json.RawMessage `json:"streak_bonus"`
}

// Get returns the household's Word of the Day settings.
func (h *WordOfTheDayHandler) Get(w http.ResponseWriter, r *http.Request) {
	hid, ok := pathUUID(w, r, "householdID")
	if !ok {
		return
	}
	out, err := h.svc.WordOfTheDay(r.Context(), currentUser(r), hid, r.Header.Get("X-Admin-PIN"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toWordOfTheDay(out))
}

// Put replaces the household's Word of the Day settings.
func (h *WordOfTheDayHandler) Put(w http.ResponseWriter, r *http.Request) {
	hid, ok := pathUUID(w, r, "householdID")
	if !ok {
		return
	}
	var req wordOfTheDayRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	out, err := h.svc.SetWordOfTheDay(r.Context(), currentUser(r), hid, app.WordOfTheDayInput{
		Enabled:     req.Enabled,
		MemberIDs:   req.MemberIDs,
		Points:      numberField(req.Points),
		StreakBonus: numberField(req.StreakBonus),
	}, r.Header.Get("X-Admin-PIN"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toWordOfTheDay(out))
}
