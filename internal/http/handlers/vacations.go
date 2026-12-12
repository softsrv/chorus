package handlers

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/http/respond"
)

type vacationServicer interface {
	Authorize(ctx context.Context, userID, householdID uuid.UUID, adminPin string) error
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
	StartDate string   `json:"start_date" contract:"required"`
	EndDate   string   `json:"end_date" contract:"required"`
	MemberIDs []string `json:"member_ids" contract:"required"`
}

// Create stores a vacation: {"start_date", "end_date", "member_ids"} with the
// dates household-local YYYY-MM-DD, both included. 201 with the vacation.
//
// The caller is authorized before anything about the body is told: a
// non-member gets 404, a non-admin 403 and a wrong or missing admin PIN 403
// whatever the body is, and only then a body that cannot be read (400 or 422)
// or a member id that is not UUID syntax (422 naming member_ids).
func (h *VacationHandler) Create(w http.ResponseWriter, r *http.Request) {
	hid, ok := pathUUID(w, r, "householdID")
	if !ok {
		return
	}
	pin := r.Header.Get("X-Admin-PIN")
	// refuse answers a body error, once the gate has passed.
	refuse := func(write func(http.ResponseWriter)) {
		if err := h.svc.Authorize(r.Context(), currentUser(r), hid, pin); err != nil {
			writeError(w, r, err)
			return
		}
		write(w)
	}
	var req vacationRequest
	if fail := parseJSON(r, &req); fail != nil {
		refuse(fail)
		return
	}
	members := make([]uuid.UUID, 0, len(req.MemberIDs))
	for i, s := range req.MemberIDs {
		id, err := uuid.Parse(s)
		if err != nil {
			refuse(func(w http.ResponseWriter) {
				respond.ValidationError(r.Context(), w, map[string]string{"member_ids": fmt.Sprintf("entry %d is not a valid id", i)})
			})
			return
		}
		members = append(members, id)
	}
	v, err := h.svc.Create(r.Context(), currentUser(r), hid, app.VacationInput{
		StartDate: req.StartDate,
		EndDate:   req.EndDate,
		MemberIDs: members,
	}, pin)
	if err != nil {
		writeError(w, r, err)
		return
	}
	respond.JSON(r.Context(), w, http.StatusCreated, toVacation(v))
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
	respond.JSON(r.Context(), w, http.StatusOK, listResponse[vacationJSON]{Items: mapSlice(vacations, toVacation)})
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
