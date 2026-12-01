package handlers

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/http/respond"
)

type vacationServicer interface {
	Create(ctx context.Context, userID, householdID uuid.UUID, in app.VacationInput, adminPin string) (app.Vacation, error)
	List(ctx context.Context, userID, householdID uuid.UUID, adminPin string) ([]app.Vacation, error)
	Delete(ctx context.Context, userID, householdID, vacationID uuid.UUID, adminPin string) error
}

// VacationHandler serves /api/v1/households/{householdID}/vacations. Every
// route is admin-only and carries the admin PIN in X-Admin-PIN once one is
// set, the list included. A caller outside the household gets 404.
type VacationHandler struct {
	svc vacationServicer
}

// NewVacationHandler constructs a VacationHandler.
func NewVacationHandler(svc vacationServicer) *VacationHandler {
	return &VacationHandler{svc: svc}
}

type vacationRequest struct {
	StartDate string      `json:"start_date"`
	EndDate   string      `json:"end_date"`
	MemberIDs []uuid.UUID `json:"member_ids"`
}

// Create stores a vacation: {"start_date", "end_date", "member_ids"} with the
// dates household-local YYYY-MM-DD, both included. 201 with the vacation.
func (h *VacationHandler) Create(w http.ResponseWriter, r *http.Request) {
	hid, ok := pathUUID(w, r, "householdID")
	if !ok {
		return
	}
	var req vacationRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	v, err := h.svc.Create(r.Context(), currentUser(r), hid, app.VacationInput{
		StartDate: req.StartDate,
		EndDate:   req.EndDate,
		MemberIDs: req.MemberIDs,
	}, r.Header.Get("X-Admin-PIN"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(w, http.StatusCreated, toVacation(v))
}

// List returns the household's vacations, earliest start first. None answers
// {"items": []}, never null.
func (h *VacationHandler) List(w http.ResponseWriter, r *http.Request) {
	hid, ok := pathUUID(w, r, "householdID")
	if !ok {
		return
	}
	vacations, err := h.svc.List(r.Context(), currentUser(r), hid, r.Header.Get("X-Admin-PIN"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(w, http.StatusOK, listResponse[vacationJSON]{Items: mapSlice(vacations, toVacation)})
}

// Delete removes one vacation, ending its protection at once. 204; 404 for a
// vacation not in the household.
func (h *VacationHandler) Delete(w http.ResponseWriter, r *http.Request) {
	hid, ok := pathUUID(w, r, "householdID")
	if !ok {
		return
	}
	vid, ok := pathUUID(w, r, "vacationID")
	if !ok {
		return
	}
	if err := h.svc.Delete(r.Context(), currentUser(r), hid, vid, r.Header.Get("X-Admin-PIN")); err != nil {
		writeError(w, r, err)
		return
	}
	respond.NoContent(w)
}
