//go:build integration

package http_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type comboWire struct {
	ID          uuid.UUID   `json:"id"`
	Name        string      `json:"name"`
	BonusPoints int32       `json:"bonus_points"`
	QuestIDs    []uuid.UUID `json:"quest_ids"`
}

type comboListWire struct {
	Items []comboWire `json:"items"`
}

func TestAPI_Combos(t *testing.T) {
	s := newTestServer(t)
	user := s.signUp("combouser")

	var hh struct {
		Items []struct {
			ID uuid.UUID `json:"id"`
		} `json:"items"`
	}
	s.expect(http.StatusOK, "GET", "/api/v1/households", user.AccessToken, nil, &hh)
	if len(hh.Items) != 1 {
		t.Fatalf("expected 1 household, got %d", len(hh.Items))
	}
	hid := hh.Items[0].ID.String()
	basePath := "/api/v1/households/" + hid + "/combos"

	// 1. Initial list is empty: {"items": []}
	var listResp comboListWire
	s.expect(http.StatusOK, "GET", basePath, user.AccessToken, nil, &listResp)
	if listResp.Items == nil || len(listResp.Items) != 0 {
		t.Fatalf("expected empty items array, got %+v", listResp.Items)
	}

	// Create quests for combos
	var q1, q2, q3 struct {
		ID uuid.UUID `json:"id"`
	}
	s.expect(http.StatusCreated, "POST", "/api/v1/households/"+hid+"/quests", user.AccessToken,
		map[string]any{"name": "Chore One", "points": 10}, &q1)
	s.expect(http.StatusCreated, "POST", "/api/v1/households/"+hid+"/quests", user.AccessToken,
		map[string]any{"name": "Chore Two", "points": 15}, &q2)
	s.expect(http.StatusCreated, "POST", "/api/v1/households/"+hid+"/quests", user.AccessToken,
		map[string]any{"name": "Chore Three", "points": 20}, &q3)

	// 2. 422 on invalid create (empty name, negative bonus, only 1 chore)
	var errResp apiError
	st := s.do("POST", basePath, user.AccessToken, map[string]any{
		"name":         "   ",
		"bonus_points": -5,
		"quest_ids":    []uuid.UUID{q1.ID},
	}, &errResp)
	if st != http.StatusUnprocessableEntity {
		t.Fatalf("invalid combo create status: got %d, want 422", st)
	}
	if errResp.Error.Fields["name"] == "" || errResp.Error.Fields["bonus_points"] == "" || errResp.Error.Fields["quest_ids"] == "" {
		t.Fatalf("expected 422 fields name, bonus_points, quest_ids; got %+v", errResp.Error.Fields)
	}

	// 3. POST 201: create valid combo
	var created comboWire
	s.expect(http.StatusCreated, "POST", basePath, user.AccessToken, map[string]any{
		"name":         "Morning Duo",
		"bonus_points": 25,
		"quest_ids":    []uuid.UUID{q1.ID, q2.ID},
	}, &created)
	if created.ID == uuid.Nil || created.Name != "Morning Duo" || created.BonusPoints != 25 || len(created.QuestIDs) != 2 {
		t.Fatalf("unexpected created combo: %+v", created)
	}
	comboPath := basePath + "/" + created.ID.String()

	// 4. GET list 200: {items: [...]}
	s.expect(http.StatusOK, "GET", basePath, user.AccessToken, nil, &listResp)
	if len(listResp.Items) != 1 || listResp.Items[0].ID != created.ID {
		t.Fatalf("expected 1 combo in list, got %+v", listResp)
	}

	// 5. GET one 200
	var got comboWire
	s.expect(http.StatusOK, "GET", comboPath, user.AccessToken, nil, &got)
	if got.ID != created.ID || got.Name != "Morning Duo" || got.BonusPoints != 25 {
		t.Fatalf("unexpected get combo: %+v", got)
	}

	// 6. PUT 200: full replacement
	var updated comboWire
	s.expect(http.StatusOK, "PUT", comboPath, user.AccessToken, map[string]any{
		"name":         "Evening Trio",
		"bonus_points": 50,
		"quest_ids":    []uuid.UUID{q2.ID, q3.ID},
	}, &updated)
	if updated.Name != "Evening Trio" || updated.BonusPoints != 50 || len(updated.QuestIDs) != 2 {
		t.Fatalf("unexpected updated combo: %+v", updated)
	}

	// Approval reports combo bonuses (CLM-14). Chore One is in no combo:
	// combo_bonuses is [] (not null). Chores Two and Three finish Evening
	// Trio: the second approval pays its bonus and says so.
	var kid struct {
		ID uuid.UUID `json:"id"`
	}
	s.expect(http.StatusCreated, "POST", "/api/v1/households/"+hid+"/family-members", user.AccessToken,
		map[string]string{"name": "Combo Kid"}, &kid)
	type approveWire struct {
		Member struct {
			ID     uuid.UUID `json:"id"`
			Points int32     `json:"points"`
		} `json:"member"`
		ComboBonuses json.RawMessage `json:"combo_bonuses"`
	}
	approve := func(questID uuid.UUID) approveWire {
		t.Helper()
		qp := "/api/v1/households/" + hid + "/quests/" + questID.String()
		s.expect(http.StatusOK, "POST", qp+"/accept", user.AccessToken, map[string]any{"member_id": kid.ID}, nil)
		s.expect(http.StatusOK, "POST", qp+"/done", user.AccessToken, map[string]any{"member_id": kid.ID}, nil)
		// Approval is by completion id: find this chore's pending completion.
		var pending struct {
			Items []struct {
				CompletionID uuid.UUID `json:"completion_id"`
				QuestID      uuid.UUID `json:"quest_id"`
			} `json:"items"`
		}
		s.expect(http.StatusOK, "GET", "/api/v1/households/"+hid+"/quests/pending", user.AccessToken, nil, &pending)
		var completionID uuid.UUID
		for _, it := range pending.Items {
			if it.QuestID == questID {
				completionID = it.CompletionID
			}
		}
		if completionID == uuid.Nil {
			t.Fatalf("no pending completion for quest %s: %+v", questID, pending.Items)
		}
		var out approveWire
		s.expect(http.StatusOK, "POST", "/api/v1/households/"+hid+"/quest-completions/"+completionID.String()+"/approve", user.AccessToken, nil, &out)
		return out
	}
	if got := approve(q1.ID); string(got.ComboBonuses) != "[]" || got.Member.Points != 10 {
		t.Fatalf("approve chore in no combo: combo_bonuses=%s points=%d, want [] and 10", got.ComboBonuses, got.Member.Points)
	}
	if got := approve(q2.ID); string(got.ComboBonuses) != "[]" || got.Member.Points != 25 {
		t.Fatalf("approve first combo chore: combo_bonuses=%s points=%d, want [] and 25", got.ComboBonuses, got.Member.Points)
	}
	last := approve(q3.ID)
	var paid []struct {
		ComboID     uuid.UUID `json:"combo_id"`
		Name        string    `json:"name"`
		BonusPoints int32     `json:"bonus_points"`
	}
	if err := json.Unmarshal(last.ComboBonuses, &paid); err != nil {
		t.Fatalf("decode combo_bonuses %s: %v", last.ComboBonuses, err)
	}
	if len(paid) != 1 || paid[0].ComboID != created.ID || paid[0].Name != "Evening Trio" || paid[0].BonusPoints != 50 {
		t.Fatalf("approve finishing combo: combo_bonuses=%s", last.ComboBonuses)
	}
	if last.Member.ID != kid.ID || last.Member.Points != 10+15+20+50 {
		t.Fatalf("approve finishing combo: member %+v, want points %d", last.Member, 10+15+20+50)
	}

	// Exercise both insert paths before enabling the admin PIN below.
	t.Run("quest link foreign key violation", func(t *testing.T) {
		installComboQuestFKTrigger(t, s, hh.Items[0].ID, q3.ID)
		payload, err := json.Marshal(map[string]any{
			"name":         "Quest Link Duo",
			"bonus_points": 30,
			"quest_ids":    []uuid.UUID{q2.ID, q3.ID},
		})
		if err != nil {
			t.Fatalf("marshal combo request: %v", err)
		}
		for _, route := range []struct{ method, path string }{
			{http.MethodPost, basePath},
			{http.MethodPut, comboPath},
		} {
			t.Run(route.method, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				req, err := http.NewRequestWithContext(ctx, route.method, s.srv.URL+route.path, bytes.NewReader(payload))
				if err != nil {
					t.Fatalf("build combo request: %v", err)
				}
				req.Header.Set("Authorization", "Bearer "+user.AccessToken)
				req.Header.Set("Content-Type", "application/json")
				resp, err := s.srv.Client().Do(req)
				if err != nil {
					t.Fatalf("send combo request: %v", err)
				}
				defer func() {
					if err := resp.Body.Close(); err != nil {
						t.Errorf("close combo response: %v", err)
					}
				}()
				var body apiError
				if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
					t.Fatalf("decode combo response (status %d): %v", resp.StatusCode, err)
				}
				if resp.StatusCode != http.StatusNotFound || body.Error.Code != "not_found" {
					t.Fatalf("got status %d, code %q; want 404 not_found", resp.StatusCode, body.Error.Code)
				}
			})
		}
	})

	// 7. Admin PIN protection (CLM-9)
	s.expect(http.StatusOK, "PUT", "/api/v1/households/"+hid+"/admin-pin", user.AccessToken,
		map[string]string{"pin": "4321"}, nil)

	// Create without PIN -> 403 admin_pin_required
	var pinErr apiError
	s.expect(http.StatusForbidden, "POST", basePath, user.AccessToken, map[string]any{
		"name": "New Combo", "bonus_points": 10, "quest_ids": []uuid.UUID{q1.ID, q2.ID},
	}, &pinErr)
	if pinErr.Error.Code != "admin_pin_required" {
		t.Fatalf("missing pin on create: got code %q, want admin_pin_required", pinErr.Error.Code)
	}

	// Create with wrong PIN -> 403 wrong_pin
	s.expectWithHeaders(http.StatusForbidden, "POST", basePath, user.AccessToken,
		map[string]string{"X-Admin-PIN": "9999"},
		map[string]any{"name": "New Combo", "bonus_points": 10, "quest_ids": []uuid.UUID{q1.ID, q2.ID}},
		&pinErr)
	if pinErr.Error.Code != "wrong_pin" {
		t.Fatalf("wrong pin on create: got code %q, want wrong_pin", pinErr.Error.Code)
	}

	// Update without PIN -> 403 admin_pin_required
	s.expect(http.StatusForbidden, "PUT", comboPath, user.AccessToken, map[string]any{
		"name": "Updated", "bonus_points": 10, "quest_ids": []uuid.UUID{q1.ID, q2.ID},
	}, &pinErr)
	if pinErr.Error.Code != "admin_pin_required" {
		t.Fatalf("missing pin on update: got code %q, want admin_pin_required", pinErr.Error.Code)
	}

	// Update with wrong PIN -> 403 wrong_pin
	s.expectWithHeaders(http.StatusForbidden, "PUT", comboPath, user.AccessToken,
		map[string]string{"X-Admin-PIN": "9999"},
		map[string]any{"name": "Updated", "bonus_points": 10, "quest_ids": []uuid.UUID{q1.ID, q2.ID}},
		&pinErr)
	if pinErr.Error.Code != "wrong_pin" {
		t.Fatalf("wrong pin on update: got code %q, want wrong_pin", pinErr.Error.Code)
	}

	// Delete without PIN -> 403 admin_pin_required
	s.expect(http.StatusForbidden, "DELETE", comboPath, user.AccessToken, nil, &pinErr)
	if pinErr.Error.Code != "admin_pin_required" {
		t.Fatalf("missing pin on delete: got code %q, want admin_pin_required", pinErr.Error.Code)
	}

	// Delete with wrong PIN -> 403 wrong_pin
	s.expectWithHeaders(http.StatusForbidden, "DELETE", comboPath, user.AccessToken,
		map[string]string{"X-Admin-PIN": "9999"}, nil, &pinErr)
	if pinErr.Error.Code != "wrong_pin" {
		t.Fatalf("wrong pin on delete: got code %q, want wrong_pin", pinErr.Error.Code)
	}

	// 8. DELETE 204 with correct PIN
	s.expectWithHeaders(http.StatusNoContent, "DELETE", comboPath, user.AccessToken,
		map[string]string{"X-Admin-PIN": "4321"}, nil, nil)

	// 9. GET one now 404
	s.expect(http.StatusNotFound, "GET", comboPath, user.AccessToken, nil, nil)

	// 10. GET list now empty {items: []}
	s.expect(http.StatusOK, "GET", basePath, user.AccessToken, nil, &listResp)
	if listResp.Items == nil || len(listResp.Items) != 0 {
		t.Fatalf("expected empty items after delete, got %+v", listResp.Items)
	}
}

func installComboQuestFKTrigger(t *testing.T, s *testServer, householdID, questID uuid.UUID) {
	t.Helper()
	// Only typed UUIDs and a generated identifier are interpolated in this DDL.
	name := "test_combo_quest_fk_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	create := func(sql, drop string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatalf("install combo quest FK fixture: %v", err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := s.pool.Exec(ctx, drop); err != nil {
				t.Errorf("remove combo quest FK fixture: %v", err)
			}
		})
	}
	create(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'test combo quest foreign key violation' USING ERRCODE = 'foreign_key_violation';
		END;
	$$`, name), "DROP FUNCTION "+name+"()")
	create(fmt.Sprintf(`CREATE TRIGGER %[1]s BEFORE INSERT ON combo_quests
		FOR EACH ROW WHEN (NEW.household_id = '%[2]s'::uuid AND NEW.quest_id = '%[3]s'::uuid)
		EXECUTE FUNCTION %[1]s()`, name, householdID, questID), "DROP TRIGGER "+name+" ON combo_quests")
}
