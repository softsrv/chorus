package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/http/respond"
)

type familyServicer interface {
	List(ctx context.Context, userID, householdID uuid.UUID) ([]app.Member, error)
	Get(ctx context.Context, userID, householdID, memberID uuid.UUID) (app.Member, error)
	Create(ctx context.Context, userID, householdID uuid.UUID, in app.FamilyMemberInput, adminPin string) (app.Member, error)
	Rename(ctx context.Context, userID, householdID, memberID uuid.UUID, in app.RenameMemberInput, adminPin string) (app.Member, error)
	Remove(ctx context.Context, userID, householdID, memberID uuid.UUID, adminPin string) error
	SetPin(ctx context.Context, userID, householdID, memberID uuid.UUID, pin string, adminPin string) (app.Member, error)
	ClearPin(ctx context.Context, userID, householdID, memberID uuid.UUID, adminPin string) (app.Member, error)
	SetAvatar(ctx context.Context, userID, householdID, memberID uuid.UUID, avatar *app.Avatar, memberPin, adminPin string) (app.Member, error)
	SetBirthday(ctx context.Context, userID, householdID, memberID uuid.UUID, birthday *string, adminPin string) (app.MemberBirthday, error)
	SetWordAge(ctx context.Context, userID, householdID, memberID uuid.UUID, wordAge *int32, adminPin string) (app.MemberBirthday, error)
	ListBirthdays(ctx context.Context, userID, householdID uuid.UUID, adminPin string) ([]app.MemberBirthday, error)
	Verify(ctx context.Context, userID, householdID, memberID uuid.UUID, pin string) (app.Member, error)
	PointsHistory(ctx context.Context, userID, householdID, memberID uuid.UUID, memberPin, adminPin string, limit, offset int32) ([]app.PointsAward, error)
	StarsPerDay(ctx context.Context, userID, householdID, memberID uuid.UUID, adminPin string) (app.MemberStarsHistory, error)
	AdjustPoints(ctx context.Context, userID, householdID, memberID uuid.UUID, in app.AdjustPointsInput, adminPin string) (app.Member, error)
	AdminPinSet(ctx context.Context, userID, householdID uuid.UUID) (bool, error)
	SetAdminPin(ctx context.Context, userID, householdID uuid.UUID, newPin, currentAdminPin string) error
	ClearAdminPin(ctx context.Context, userID, householdID uuid.UUID, currentAdminPin string) error
	VerifyAdminPin(ctx context.Context, userID, householdID uuid.UUID, pin string) error
}

// FamilyMemberHandler serves family member CRUD endpoints.
type FamilyMemberHandler struct {
	svc familyServicer
}

// NewFamilyMemberHandler constructs a FamilyMemberHandler.
func NewFamilyMemberHandler(svc familyServicer) *FamilyMemberHandler {
	return &FamilyMemberHandler{svc: svc}
}

type memberResponse struct {
	ID          uuid.UUID `json:"id"`
	HouseholdID uuid.UUID `json:"household_id"`
	Name        string    `json:"name"`
	HasPin      bool      `json:"has_pin"`
	Points      int32     `json:"points"`
	// PointsPercent is the percentage of a quest's set star values (points,
	// teamwork, streak and combo bonuses) this member earns today, by age:
	// 100 at 5 or under or with no birthday, 10 more per year to 220 at 17,
	// and 0 for an adult of 18 or more. Clients show kids their scaled values.
	PointsPercent int32 `json:"points_percent"`
	// Avatar is the member's chosen buddy and color, null until one is picked
	// (clients then draw a default derived from the member id).
	Avatar    *avatarJSON `json:"avatar"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

type avatarJSON struct {
	Buddy string `json:"buddy"`
	Color string `json:"color"`
}

func toMemberResponse(m app.Member) memberResponse {
	var avatar *avatarJSON
	if m.Avatar != nil {
		avatar = &avatarJSON{Buddy: m.Avatar.Buddy, Color: m.Avatar.Color}
	}
	return memberResponse{
		Avatar:        avatar,
		ID:            m.ID,
		HouseholdID:   m.HouseholdID,
		Name:          m.Name,
		HasPin:        m.HasPin,
		Points:        m.Points,
		PointsPercent: m.PointsPercent,
		CreatedAt:     m.CreatedAt.UTC(),
		UpdatedAt:     m.UpdatedAt.UTC(),
	}
}

type createMemberRequest struct {
	Name string `json:"name" contract:"required"`
	PIN  string `json:"pin"`
}

type renameMemberRequest struct {
	Name string `json:"name" contract:"required"`
}

type setMemberPinRequest struct {
	PIN string `json:"pin" contract:"required"`
}

// setAvatarRequest is the body of PUT .../avatar: a buddy and a color, or
// both null to clear the avatar.
type setAvatarRequest struct {
	Buddy *string `json:"buddy"`
	Color *string `json:"color"`
}

// setBirthdayRequest is the body of PUT .../birthday: a YYYY-MM-DD date, or
// null to clear it.
type setBirthdayRequest struct {
	Birthday *string `json:"birthday"`
}

// setWordAgeRequest is the body of PUT .../word-age: a whole number from 5 to
// 18, or null to clear it (the member's own age then picks their word).
type setWordAgeRequest struct {
	WordAge *int32 `json:"word_age"`
}

// birthdayJSON is one member's birthday and Word of the Day age as only the
// admin reads them, through the admin-PIN-gated birthday and word-age routes.
// memberResponse never carries them. WordAge is null until one is set.
type birthdayJSON struct {
	MemberID uuid.UUID `json:"member_id"`
	Birthday *string   `json:"birthday"`
	Age      *int32    `json:"age"`
	WordAge  *int32    `json:"word_age"`
}

// dailyStarsJSON is what a member earned on one household-local day.
type dailyStarsJSON struct {
	Date  string `json:"date"`
	Stars int64  `json:"stars"`
}

// starsPerDayJSON is a member's stars per day for the grown-ups: days oldest
// first ending today, and the household-local date the member was added.
type starsPerDayJSON struct {
	Days        []dailyStarsJSON `json:"days"`
	MemberSince string           `json:"member_since"`
}

func toStarsPerDayJSON(s app.MemberStarsHistory) starsPerDayJSON {
	days := mapSlice(s.Days, func(d app.DailyStars) dailyStarsJSON { return dailyStarsJSON{Date: d.Date, Stars: d.Stars} })
	if days == nil {
		days = []dailyStarsJSON{}
	}
	return starsPerDayJSON{Days: days, MemberSince: s.MemberSince}
}

func toBirthdayJSON(b app.MemberBirthday) birthdayJSON {
	return birthdayJSON{MemberID: b.MemberID, Birthday: b.Birthday, Age: b.Age, WordAge: b.WordAge}
}

type verifyMemberPinRequest struct {
	PIN string `json:"pin"`
}

type adminPinRequest struct {
	PIN string `json:"pin" contract:"required"`
}

type adminPinStatusResponse struct {
	Set bool `json:"set"`
}

// pointsAdjustmentRequest is the body of an admin points adjustment. points
// stays raw so a wrong-typed value is reported as a field error on points.
type pointsAdjustmentRequest struct {
	Points json.RawMessage `json:"points" contract:"required"`
	Reason string          `json:"reason"`
}

func parseHouseholdID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	if r.PathValue("householdID") != "" {
		return pathUUID(w, r, "householdID")
	}
	return pathUUID(w, r, "id")
}

func parseMemberIDs(w http.ResponseWriter, r *http.Request) (hid, mid uuid.UUID, ok bool) {
	if hid, ok = parseHouseholdID(w, r); !ok {
		return
	}
	if r.PathValue("memberID") != "" {
		mid, ok = pathUUID(w, r, "memberID")
		return
	}
	mid, ok = pathUUID(w, r, "id")
	return
}

// List returns all family members in the household.
func (h *FamilyMemberHandler) List(w http.ResponseWriter, r *http.Request) {
	hid, ok := parseHouseholdID(w, r)
	if !ok {
		return
	}
	members, err := h.svc.List(r.Context(), currentUser(r), hid)
	if err != nil {
		writeError(w, r, err)
		return
	}
	items := mapSlice(members, toMemberResponse)
	if items == nil {
		items = []memberResponse{}
	}
	respond.JSON(r.Context(), w, http.StatusOK, listResponse[memberResponse]{
		Items: items,
	})
}

// Create adds a new family member to the household.
func (h *FamilyMemberHandler) Create(w http.ResponseWriter, r *http.Request) {
	hid, ok := parseHouseholdID(w, r)
	if !ok {
		return
	}
	var req createMemberRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	adminPin := r.Header.Get("X-Admin-PIN")
	m, err := h.svc.Create(r.Context(), currentUser(r), hid, app.FamilyMemberInput{
		Name: req.Name,
		PIN:  req.PIN,
	}, adminPin)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusCreated, toMemberResponse(m))
}

// Get returns one family member.
func (h *FamilyMemberHandler) Get(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	m, err := h.svc.Get(r.Context(), currentUser(r), hid, mid)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toMemberResponse(m))
}

// Rename updates a family member's name.
func (h *FamilyMemberHandler) Rename(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	var req renameMemberRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	adminPin := r.Header.Get("X-Admin-PIN")
	m, err := h.svc.Rename(r.Context(), currentUser(r), hid, mid, app.RenameMemberInput{
		Name: req.Name,
	}, adminPin)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toMemberResponse(m))
}

// Delete removes a family member.
func (h *FamilyMemberHandler) Delete(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	adminPin := r.Header.Get("X-Admin-PIN")
	if err := h.svc.Remove(r.Context(), currentUser(r), hid, mid, adminPin); err != nil {
		writeError(w, r, err)
		return
	}
	respond.NoContent(w)
}

// SetPin sets or updates a family member's PIN.
func (h *FamilyMemberHandler) SetPin(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	var req setMemberPinRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	adminPin := r.Header.Get("X-Admin-PIN")
	m, err := h.svc.SetPin(r.Context(), currentUser(r), hid, mid, req.PIN, adminPin)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toMemberResponse(m))
}

// ClearPin removes a family member's PIN.
func (h *FamilyMemberHandler) ClearPin(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	adminPin := r.Header.Get("X-Admin-PIN")
	m, err := h.svc.ClearPin(r.Context(), currentUser(r), hid, mid, adminPin)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toMemberResponse(m))
}

// SetAvatar sets or clears (both null) a family member's avatar. The member's
// PIN (X-Member-PIN) or the admin PIN (X-Admin-PIN) authorizes it.
// PUT /api/v1/households/{householdID}/family-members/{memberID}/avatar
func (h *FamilyMemberHandler) SetAvatar(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	var req setAvatarRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	var avatar *app.Avatar
	if req.Buddy != nil || req.Color != nil {
		avatar = &app.Avatar{}
		if req.Buddy != nil {
			avatar.Buddy = *req.Buddy
		}
		if req.Color != nil {
			avatar.Color = *req.Color
		}
	}
	memberPin := r.Header.Get("X-Member-PIN")
	adminPin := r.Header.Get("X-Admin-PIN")
	m, err := h.svc.SetAvatar(r.Context(), currentUser(r), hid, mid, avatar, memberPin, adminPin)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toMemberResponse(m))
}

// SetBirthday sets or clears (null) a family member's birthday.
// PUT /api/v1/households/{householdID}/family-members/{memberID}/birthday
func (h *FamilyMemberHandler) SetBirthday(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	var req setBirthdayRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	adminPin := r.Header.Get("X-Admin-PIN")
	b, err := h.svc.SetBirthday(r.Context(), currentUser(r), hid, mid, req.Birthday, adminPin)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toBirthdayJSON(b))
}

// SetWordAge sets or clears (null) a family member's Word of the Day age.
// PUT /api/v1/households/{householdID}/family-members/{memberID}/word-age
func (h *FamilyMemberHandler) SetWordAge(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	var req setWordAgeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	adminPin := r.Header.Get("X-Admin-PIN")
	b, err := h.svc.SetWordAge(r.Context(), currentUser(r), hid, mid, req.WordAge, adminPin)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toBirthdayJSON(b))
}

// Birthdays lists every member's birthday and age for the admin.
// GET /api/v1/households/{householdID}/family-members/birthdays
func (h *FamilyMemberHandler) Birthdays(w http.ResponseWriter, r *http.Request) {
	hid, ok := parseHouseholdID(w, r)
	if !ok {
		return
	}
	adminPin := r.Header.Get("X-Admin-PIN")
	items, err := h.svc.ListBirthdays(r.Context(), currentUser(r), hid, adminPin)
	if err != nil {
		writeError(w, r, err)
		return
	}
	out := mapSlice(items, toBirthdayJSON)
	if out == nil {
		out = []birthdayJSON{}
	}
	respond.JSON(r.Context(), w, http.StatusOK, listResponse[birthdayJSON]{Items: out})
}

// Verify verifies a family member's PIN.
// POST /api/v1/households/{householdID}/family-members/{memberID}/verify
func (h *FamilyMemberHandler) Verify(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	var req verifyMemberPinRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	m, err := h.svc.Verify(r.Context(), currentUser(r), hid, mid, req.PIN)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toMemberResponse(m))
}

// AdminPinStatus returns whether an admin PIN is set.
// GET /api/v1/households/{householdID}/admin-pin
func (h *FamilyMemberHandler) AdminPinStatus(w http.ResponseWriter, r *http.Request) {
	hid, ok := parseHouseholdID(w, r)
	if !ok {
		return
	}
	set, err := h.svc.AdminPinSet(r.Context(), currentUser(r), hid)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, adminPinStatusResponse{Set: set})
}

// SetAdminPin sets or changes the household's admin PIN.
// PUT /api/v1/households/{householdID}/admin-pin
func (h *FamilyMemberHandler) SetAdminPin(w http.ResponseWriter, r *http.Request) {
	hid, ok := parseHouseholdID(w, r)
	if !ok {
		return
	}
	var req adminPinRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	currentAdminPin := r.Header.Get("X-Admin-PIN")
	if err := h.svc.SetAdminPin(r.Context(), currentUser(r), hid, req.PIN, currentAdminPin); err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, adminPinStatusResponse{Set: true})
}

// ClearAdminPin deletes the household's admin PIN.
// DELETE /api/v1/households/{householdID}/admin-pin
func (h *FamilyMemberHandler) ClearAdminPin(w http.ResponseWriter, r *http.Request) {
	hid, ok := parseHouseholdID(w, r)
	if !ok {
		return
	}
	currentAdminPin := r.Header.Get("X-Admin-PIN")
	if err := h.svc.ClearAdminPin(r.Context(), currentUser(r), hid, currentAdminPin); err != nil {
		writeError(w, r, err)
		return
	}
	respond.NoContent(w)
}

// VerifyAdminPin verifies the household's admin PIN.
// POST /api/v1/households/{householdID}/admin-pin/verify
func (h *FamilyMemberHandler) VerifyAdminPin(w http.ResponseWriter, r *http.Request) {
	hid, ok := parseHouseholdID(w, r)
	if !ok {
		return
	}
	var req adminPinRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := h.svc.VerifyAdminPin(r.Context(), currentUser(r), hid, req.PIN); err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, emptyBody{})
}

// PointsHistory returns a member's points awards newest first, paged by
// historyPage.
// GET /api/v1/households/{householdID}/family-members/{memberID}/points-history
func (h *FamilyMemberHandler) PointsHistory(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	limit, offset, err := historyPage(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	memberPin := r.Header.Get("X-Member-PIN")
	adminPin := r.Header.Get("X-Admin-PIN")
	awards, err := h.svc.PointsHistory(r.Context(), currentUser(r), hid, mid, memberPin, adminPin, limit, offset)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, listResponse[pointsAwardJSON]{
		Items: mapSlice(awards, toPointsAward),
	})
}

// StarsPerDay returns the stars a member earned on each of the last days, for
// the grown-ups' member page.
// GET /api/v1/households/{householdID}/family-members/{memberID}/stars-per-day
func (h *FamilyMemberHandler) StarsPerDay(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	hist, err := h.svc.StarsPerDay(r.Context(), currentUser(r), hid, mid, r.Header.Get("X-Admin-PIN"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toStarsPerDayJSON(hist))
}

// AdjustPoints adds or removes an admin's points for a member and returns
// the member at the new total.
// POST /api/v1/households/{householdID}/family-members/{memberID}/points-adjustments
func (h *FamilyMemberHandler) AdjustPoints(w http.ResponseWriter, r *http.Request) {
	hid, mid, ok := parseMemberIDs(w, r)
	if !ok {
		return
	}
	var req pointsAdjustmentRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	m, err := h.svc.AdjustPoints(r.Context(), currentUser(r), hid, mid, app.AdjustPointsInput{
		Points: numberField(req.Points),
		Reason: req.Reason,
	}, r.Header.Get("X-Admin-PIN"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusOK, toMemberResponse(m))
}
