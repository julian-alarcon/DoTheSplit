package server_test

import (
	"maps"
	"net/http"
	"strings"
	"testing"
)

// TestStrictJSONRejectsUnknownFields asserts the contract documented in
// AGENTS.md: every request body uses additionalProperties: false. A typo'd
// or smuggled field must surface as a 400 from bindStrictJSON before the
// service ever sees it - this is what blocks mass-assignment attacks
// (TestRegisterRejectsRoleField is the canonical regression for this).
//
// We exercise a representative set of every shape: public auth, public
// setup, authenticated me/groups/expenses/settlements/recurring. The
// "extra" field name varies per row to avoid accidental valid-field
// collisions in future refactors.
func TestStrictJSONRejectsUnknownFields(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	// Establish two members + one group + one expense + one settlement so
	// every endpoint under test has live IDs to point at.
	alice, aCookie := registerUser(t, base, "alice@test.dev", "passwordpassword", "Alice")
	bob, _ := registerUser(t, base, "bob@test.dev", "passwordpassword", "Bob")

	resp, group := request(t, "POST", base+"/v1/groups", map[string]any{
		"name":             "Trip",
		"default_currency": "EUR",
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", group, resp.StatusCode, http.StatusCreated)
	}
	groupID := group["id"].(string)

	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members", map[string]any{
		"email": "bob@test.dev",
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, cats := requestList(t, "GET", base+"/v1/categories", nil, aCookie)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	categoryID := cats[0]["id"].(string)

	resp, expense := request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description":  "Dinner",
		"amount_cents": 2000,
		"payer_id":     alice["id"],
		"category_id":  categoryID,
		"mode":         "equal",
		"splits": []map[string]any{
			{"user_id": alice["id"]},
			{"user_id": bob["id"]},
		},
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", expense, resp.StatusCode, http.StatusCreated)
	}
	expenseID := expense["id"].(string)

	resp, settlement := request(t, "POST", base+"/v1/groups/"+groupID+"/settlements", map[string]any{
		"to_user_id":   bob["id"],
		"amount_cents": 100,
	}, aCookie)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", settlement, resp.StatusCode, http.StatusCreated)
	}
	settlementID := settlement["id"].(string)

	cases := []struct {
		name       string
		method     string
		path       string
		auth       *http.Cookie // nil = anonymous
		body       map[string]any
		extraField string
	}{
		// Public auth
		{
			name:   "register",
			method: "POST",
			path:   "/v1/auth/register",
			body: map[string]any{
				"email": "x@test.dev", "password": "passwordpassword", "display_name": "X",
			},
			extraField: "role", // mass-assignment regression
		},
		{
			name:   "issue_token",
			method: "POST",
			path:   "/v1/auth/token",
			body: map[string]any{
				"email": "alice@test.dev", "password": "passwordpassword",
			},
			extraField: "remember_me",
		},
		// Credential-bearing auth endpoints. Several of these also answer 400
		// for a bad code, which is why the loop asserts the unknown field is
		// named in the error, not just the status.
		{
			name:   "complete_setup",
			method: "POST",
			path:   "/v1/setup/admin",
			body: map[string]any{
				"token": "not-a-real-token", "email": "y@test.dev", "password": "passwordpassword", "display_name": "Y",
			},
			extraField: "role",
		},
		{
			name:       "verify_email",
			method:     "POST",
			path:       "/v1/auth/verify",
			body:       map[string]any{"email": "alice@test.dev", "code": "123456"},
			extraField: "user_id",
		},
		{
			name:       "resend_verification",
			method:     "POST",
			path:       "/v1/auth/verify/resend",
			body:       map[string]any{"email": "alice@test.dev"},
			extraField: "purpose",
		},
		{
			name:       "request_password_reset",
			method:     "POST",
			path:       "/v1/auth/password-reset/request",
			body:       map[string]any{"email": "alice@test.dev"},
			extraField: "new_password",
		},
		{
			name:   "confirm_password_reset",
			method: "POST",
			path:   "/v1/auth/password-reset/confirm",
			body: map[string]any{
				"email": "alice@test.dev", "code": "123456", "new_password": "newpasswordnew",
			},
			extraField: "user_id",
		},
		{
			name:       "change_email_request",
			method:     "POST",
			path:       "/v1/me/email/change-request",
			auth:       aCookie,
			body:       map[string]any{"new_email": "alice2@test.dev", "password": "passwordpassword"},
			extraField: "skip_verification",
		},
		{
			name:       "change_email_confirm",
			method:     "POST",
			path:       "/v1/me/email/change-confirm",
			auth:       aCookie,
			body:       map[string]any{"code": "123456"},
			extraField: "new_email",
		},
		// Authenticated me
		{
			name:   "patch_me",
			method: "PATCH",
			path:   "/v1/me",
			auth:   aCookie,
			body: map[string]any{
				"display_name": "Alice Renamed",
			},
			extraField: "is_admin",
		},
		{
			name:   "change_password",
			method: "POST",
			path:   "/v1/me/password",
			auth:   aCookie,
			body: map[string]any{
				"old_password": "passwordpassword", "new_password": "newpasswordnew",
			},
			extraField: "user_id",
		},
		{
			name:   "delete_me",
			method: "DELETE",
			path:   "/v1/me",
			auth:   aCookie,
			body: map[string]any{
				"password": "passwordpassword",
			},
			extraField: "force",
		},
		{
			name:   "set_avatar",
			method: "PUT",
			path:   "/v1/me/avatar",
			auth:   aCookie,
			body: map[string]any{
				"png_base64": "iVBORw0KGgo=",
			},
			extraField: "scale",
		},
		// Groups
		{
			name:   "create_group",
			method: "POST",
			path:   "/v1/groups",
			auth:   aCookie,
			body: map[string]any{
				"name": "G2", "default_currency": "EUR",
			},
			extraField: "owner_id",
		},
		{
			name:   "patch_group",
			method: "PATCH",
			path:   "/v1/groups/" + groupID,
			auth:   aCookie,
			body: map[string]any{
				"name": "Renamed",
			},
			// created_by is a real field (ownership transfer), so smuggle
			// something the schema has never had.
			extraField: "owner_id",
		},
		{
			name:   "add_member",
			method: "POST",
			path:   "/v1/groups/" + groupID + "/members",
			auth:   aCookie,
			body: map[string]any{
				"email": "ghost@test.dev",
			},
			extraField: "role",
		},
		// Expenses
		{
			name:   "create_expense",
			method: "POST",
			path:   "/v1/groups/" + groupID + "/expenses",
			auth:   aCookie,
			body: map[string]any{
				"description":  "T",
				"amount_cents": 100,
				"payer_id":     alice["id"],
				"category_id":  categoryID,
				"mode":         "equal",
				"splits": []map[string]any{
					{"user_id": alice["id"]},
				},
			},
			extraField: "deleted_at",
		},
		{
			name:   "update_expense",
			method: "PATCH",
			path:   "/v1/expenses/" + expenseID,
			auth:   aCookie,
			body: map[string]any{
				"description": "Updated",
			},
			extraField: "group_id",
		},
		// Settlements
		{
			name:   "create_settlement",
			method: "POST",
			path:   "/v1/groups/" + groupID + "/settlements",
			auth:   aCookie,
			body: map[string]any{
				"to_user_id":   bob["id"],
				"amount_cents": 100,
			},
			extraField: "approved_by",
		},
		{
			name:   "update_settlement",
			method: "PATCH",
			path:   "/v1/settlements/" + settlementID,
			auth:   aCookie,
			body: map[string]any{
				"amount_cents": 250,
			},
			extraField: "group_id",
		},
		// Imports
		{
			name:   "import_splitwise",
			method: "POST",
			path:   "/v1/imports/splitwise",
			auth:   aCookie,
			body: map[string]any{
				"csv":              "Date,Description,Category,Cost,Currency,Alice,Bob\n2024-01-01,A,Dining out,4.00,EUR,2.00,-2.00\n",
				"group_name":       "G",
				"default_currency": "EUR",
				"members": []map[string]any{
					{"csv_name": "Alice", "email": "alice@test.dev"},
					{"csv_name": "Bob", "email": "bob@test.dev"},
				},
			},
			extraField: "auto_apply",
		},
		{
			name:   "import_dothesplit",
			method: "POST",
			path:   "/v1/imports/dothesplit",
			auth:   aCookie,
			body: map[string]any{
				"csv":              "Date,Description,Category,Cost,Currency,Alice,Bob\n2024-01-01,A,Dining out,4.00,EUR,2.00,-2.00\n",
				"group_name":       "G",
				"default_currency": "EUR",
				"members": []map[string]any{
					{"csv_name": "Alice", "email": "alice@test.dev"},
					{"csv_name": "Bob", "email": "bob@test.dev"},
				},
			},
			extraField: "auto_apply",
		},
		{
			name:   "import_group_expenses_csv",
			method: "POST",
			path:   "/v1/groups/" + groupID + "/imports/expenses",
			auth:   aCookie,
			body: map[string]any{
				"csv": "Date,Description,Category,Cost,Currency\n2026-06-01,Pizza,Food,10.00,EUR\n",
			},
			extraField: "auto_apply",
		},
		// Recurring
		{
			name:   "create_recurring",
			method: "POST",
			path:   "/v1/groups/" + groupID + "/recurring-expenses",
			auth:   aCookie,
			body: map[string]any{
				"description":  "Rent",
				"amount_cents": 100,
				"payer_id":     alice["id"],
				"category_id":  categoryID,
				"mode":         "equal",
				"splits":       []map[string]any{{"user_id": alice["id"]}},
				"cadence":      "monthly",
				"next_run_at":  "2030-01-01T12:00:00Z",
			},
			extraField: "owner",
		},
		// Notification prefs + admin (alice is the bootstrap admin). Every
		// row is rejected before the handler acts, so the shared state holds.
		{
			name:       "patch_notifications",
			method:     "PATCH",
			path:       "/v1/me/notifications",
			auth:       aCookie,
			body:       map[string]any{"notify_settlement": true},
			extraField: "notify_everything",
		},
		{
			name:       "admin_create_user",
			method:     "POST",
			path:       "/v1/admin/users",
			auth:       aCookie,
			body:       map[string]any{"email": "new@test.dev", "display_name": "New"},
			extraField: "password",
		},
		{
			name:       "admin_delete_user",
			method:     "DELETE",
			path:       "/v1/admin/users/" + bob["id"].(string),
			auth:       aCookie,
			body:       map[string]any{"password": "passwordpassword"},
			extraField: "hard",
		},
		{
			name:       "admin_reset_user_password",
			method:     "POST",
			path:       "/v1/admin/users/" + bob["id"].(string) + "/password",
			auth:       aCookie,
			body:       map[string]any{"password": "passwordpassword"},
			extraField: "new_password",
		},
		{
			name:       "admin_set_user_role",
			method:     "PATCH",
			path:       "/v1/admin/users/" + bob["id"].(string) + "/role",
			auth:       aCookie,
			body:       map[string]any{"role": "admin", "password": "passwordpassword"},
			extraField: "is_admin",
		},
		{
			name:       "admin_delete_group",
			method:     "DELETE",
			path:       "/v1/admin/groups/" + groupID,
			auth:       aCookie,
			body:       map[string]any{"password": "passwordpassword"},
			extraField: "cascade",
		},
		{
			name:   "admin_update_smtp",
			method: "PUT",
			path:   "/v1/admin/smtp",
			auth:   aCookie,
			body: map[string]any{
				"host": "mail.example.test", "port": 587,
				"from_address": "noreply@example.test", "tls_mode": "starttls",
			},
			extraField: "password",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{}
			maps.Copy(body, tc.body)
			body[tc.extraField] = "smuggled"

			resp, out := request(t, tc.method, base+tc.path, body, tc.auth)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s %s with unknown field %q must be 400, got %d body=%v: resp.StatusCode = %v, want %v", tc.method, tc.path, tc.extraField, resp.StatusCode, out, resp.StatusCode, http.StatusBadRequest)
			}
			// A 400 alone is not proof: some endpoints also 400 on a bad
			// code. The strict decoder names the rejected field.
			msg, _ := out["message"].(string)
			if !strings.Contains(msg, `unknown field "`+tc.extraField+`"`) {
				t.Fatalf("%s %s must reject the unknown field itself, got body=%v: msg = %q, want it to contain %v", tc.method, tc.path, out, msg, `unknown field "`+tc.extraField+`"`)
			}
		})
	}
}
