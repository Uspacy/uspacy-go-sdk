package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Uspacy/uspacy-go-sdk/v2/activities"
	"github.com/Uspacy/uspacy-go-sdk/v2/crm"
	"github.com/Uspacy/uspacy-go-sdk/v2/task"
	"github.com/Uspacy/uspacy-go-sdk/v2/user"
)

func TestBuildURL(t *testing.T) {
	us := &Uspacy{mainHost: "https://example.uspacy.ua"}

	cases := []struct {
		name  string
		parts []string
		want  string
	}{
		{
			"joins parts with single slashes",
			[]string{"crm/v1/", "entities/contacts/", "5"},
			"https://example.uspacy.ua/crm/v1/entities/contacts/5",
		},
		{
			"trims duplicate slashes",
			[]string{"/crm/v1/", "/entities/contacts/"},
			"https://example.uspacy.ua/crm/v1/entities/contacts",
		},
		{
			"skips empty parts",
			[]string{"crm/v1", "", "entities/deals"},
			"https://example.uspacy.ua/crm/v1/entities/deals",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := us.buildURL(tc.parts...); got != tc.want {
				t.Errorf("buildURL(%v) = %q, want %q", tc.parts, got, tc.want)
			}
		})
	}
}

// Regression for PatchEntity/EntityMassEdit building URLs without a slash
// between the entity and the trailing segment: buildURL trims the trailing
// slash that crm.EntityUrl carries, so appending the id with plain string
// concatenation produced /crm/v1/entities/contacts5 (matched by the backend
// as the collection route and rejected with 405). The trailing segment must
// be passed to buildURL as its own part.
func TestPatchEntityURLHasSlashBeforeID(t *testing.T) {
	us := &Uspacy{mainHost: "https://example.uspacy.ua"}

	got := us.buildURL(crm.VersionUrl, fmt.Sprintf(crm.EntityUrl, "contacts"), "5")
	want := "https://example.uspacy.ua/crm/v1/entities/contacts/5"
	if got != want {
		t.Errorf("PatchEntity URL = %q, want %q", got, want)
	}

	got = us.buildURL(crm.VersionUrl, fmt.Sprintf(crm.EntityUrl, "contacts"), "mass_edit")
	want = "https://example.uspacy.ua/crm/v1/entities/contacts/mass_edit"
	if got != want {
		t.Errorf("EntityMassEdit URL = %q, want %q", got, want)
	}
}

// Regression for the activity URLs: they were /activities/v1/entities/{id} and
// /activities/v1/entities/mass_deletion, which the API doesn't serve. It serves one activity and
// mass deletion under the activities collection.
func TestActivityMethodsCallTheActivitiesCollection(t *testing.T) {
	// The handler runs on the server's goroutine; each call must make exactly one request.
	var (
		mu  sync.Mutex
		got []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":9}`)
	}))
	defer server.Close()
	requests := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
	us := New("token", "", server.URL)
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		call func() error
		want string
	}{
		{"GetActivity", func() error { _, err := us.GetActivity(ctx, 9, nil); return err }, "GET /activities/v1/activities/9"},
		{"PatchActivity", func() error { return us.PatchActivity(ctx, 9, map[string]any{"status": "done"}) }, "PATCH /activities/v1/activities/9"},
		{"DeleteActivity", func() error { _, err := us.DeleteActivity(ctx, 9); return err }, "DELETE /activities/v1/activities/9"},
		{"MassDeleteActivities", func() error {
			_, err := us.MassDeleteActivities(ctx, activities.MassDeletionBody{EntityIds: []string{"9"}})
			return err
		}, "DELETE /activities/v1/activities/mass_deletion"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			got = nil
			mu.Unlock()
			if err := tc.call(); err != nil {
				t.Fatalf("%s() error = %v", tc.name, err)
			}
			if reqs := requests(); len(reqs) != 1 || reqs[0] != tc.want {
				t.Errorf("requests = %q, want [%q]", reqs, tc.want)
			}
		})
	}
}

// Regression for PatchUser and PatchFunnelStage sending a whole struct: the fields the
// caller did not set went out as zero values ("registered": false, "email": null,
// "color": ""), so the backend could overwrite them. They now send only the given keys,
// including explicit zero values such as "active": false.
func TestPatchMethodsSendOnlyGivenFields(t *testing.T) {
	type request struct {
		line string
		body map[string]any
	}
	// The handler runs on the server's goroutine; each call must make exactly one request.
	var (
		mu  sync.Mutex
		got []request
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("body %q is not a JSON object: %v", raw, err)
		}
		mu.Lock()
		got = append(got, request{r.Method + " " + r.URL.Path, body})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":7}`)
	}))
	defer server.Close()
	requests := func() []request {
		mu.Lock()
		defer mu.Unlock()
		return append([]request(nil), got...)
	}
	us := New("token", "", server.URL)
	ctx := context.Background()

	for _, tc := range []struct {
		name     string
		call     func() error
		wantReq  string
		wantBody map[string]any
	}{
		{"PatchUser", func() error {
			_, err := us.PatchUser(ctx, 7, map[string]any{"firstName": "John", "active": false})
			return err
		}, "PATCH /company/v1/users/7", map[string]any{"firstName": "John", "active": false}},
		{"PatchFunnelStage", func() error {
			_, err := us.PatchFunnelStage(ctx, "deals", 7, map[string]any{"title": "Won"})
			return err
		}, "PATCH /crm/v1/entities/deals/kanban/stage/7", map[string]any{"title": "Won"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			got = nil
			mu.Unlock()
			if err := tc.call(); err != nil {
				t.Fatalf("%s() error = %v", tc.name, err)
			}
			reqs := requests()
			if len(reqs) != 1 {
				t.Fatalf("got %d requests, want 1: %v", len(reqs), reqs)
			}
			if reqs[0].line != tc.wantReq {
				t.Errorf("request = %q, want %q", reqs[0].line, tc.wantReq)
			}
			if !reflect.DeepEqual(reqs[0].body, tc.wantBody) {
				t.Errorf("body = %v, want %v", reqs[0].body, tc.wantBody)
			}
		})
	}
}

// --- User custom fields ---

// recordedRequest is a request seen by recordingServer.
type recordedRequest struct {
	line string // method and request URI
	body []byte
}

// recordingServer answers every request with resp as JSON, or with 204 when resp is "",
// and records each request, so a test can check that a call made exactly the expected one.
func recordingServer(t *testing.T, resp string) (*httptest.Server, func() []recordedRequest) {
	t.Helper()
	// The handler runs on the server's goroutine.
	var (
		mu  sync.Mutex
		got []recordedRequest
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		mu.Lock()
		got = append(got, recordedRequest{r.Method + " " + r.URL.RequestURI(), raw})
		mu.Unlock()
		if resp == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, resp)
	}))
	t.Cleanup(server.Close)
	return server, func() []recordedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedRequest(nil), got...)
	}
}

// onlyRequest fails the test unless reqs is exactly one request, to want, and returns it.
func onlyRequest(t *testing.T, reqs []recordedRequest, want string) recordedRequest {
	t.Helper()
	if len(reqs) != 1 || reqs[0].line != want {
		lines := make([]string, len(reqs))
		for i, r := range reqs {
			lines[i] = r.line
		}
		t.Fatalf("requests = %q, want [%q]", lines, want)
	}
	return reqs[0]
}

func TestUserFieldMethodsRequests(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		call     func(us *Uspacy) error
		wantReq  string
		wantBody string // JSON; "" = no body
		resp     string // "" = 204 No Content
	}{
		{"GetUserFields", func(us *Uspacy) error {
			_, err := us.GetUserFields(ctx)
			return err
		}, "GET /company/v1/custom_fields/users/fields", "", `[]`},
		{"GetUserField", func(us *Uspacy) error {
			_, err := us.GetUserField(ctx, "favourite_colour")
			return err
		}, "GET /company/v1/custom_fields/users/fields/favourite_colour", "", `{}`},
		// Zero FieldSectionId, EntityReferenceId and Sort are left out (the backend rejects
		// field_section_id 0), as are the empty Values, Access and permission roles.
		{"CreateUserField", func(us *Uspacy) error {
			_, err := us.CreateUserField(ctx, user.Field{
				Name: "Favourite colour", Type: "list", Editable: true, Show: true, Multiple: true, FieldSectionId: 3,
				Permissions: &user.FieldPermissions{View: user.FieldPermission{All: true}, Edit: user.FieldPermission{Users: []int{5}}},
			})
			return err
		}, "POST /company/v1/custom_fields/users/fields", `{
			"name":"Favourite colour","code":"","type":"list","required":false,"editable":true,"show":true,
			"hidden":false,"multiple":true,"system_field":false,"base_field":false,"field_section_id":3,
			"default_value":"","tooltip":"","display_in_tabs":false,
			"permissions":{"view":{"all":true},"edit":{"all":false,"users":[5]}}
		}`, `{}`},
		{"PatchUserField", func(us *Uspacy) error {
			_, err := us.PatchUserField(ctx, "favourite_colour", map[string]any{"name": "Colour", "show": false})
			return err
		}, "PATCH /company/v1/custom_fields/users/fields/favourite_colour", `{"name":"Colour","show":false}`, `{}`},
		{"DeleteUserField", func(us *Uspacy) error {
			return us.DeleteUserField(ctx, "favourite_colour")
		}, "DELETE /company/v1/custom_fields/users/fields/favourite_colour", "", ""},
		{"GetUserListValues", func(us *Uspacy) error {
			_, err := us.GetUserListValues(ctx, "favourite_colour")
			return err
		}, "GET /company/v1/custom_fields/users/lists/favourite_colour", "", `[]`},
		{"CreateUserListValues", func(us *Uspacy) error {
			_, err := us.CreateUserListValues(ctx, "favourite_colour", []user.ListValue{{Title: "Red", Value: "red", Color: "#FF4C51", Sort: 10}})
			return err
		}, "POST /company/v1/custom_fields/users/lists/favourite_colour",
			`[{"title":"Red","value":"red","color":"#FF4C51","sort":10,"selected":false}]`, `[]`},
		{"DeleteUserListValue", func(us *Uspacy) error {
			return us.DeleteUserListValue(ctx, "favourite_colour", "red")
		}, "DELETE /company/v1/custom_fields/users/lists/favourite_colour/red", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, requests := recordingServer(t, tc.resp)
			if err := tc.call(New("token", "", server.URL)); err != nil {
				t.Fatalf("%s() error = %v", tc.name, err)
			}
			body := onlyRequest(t, requests(), tc.wantReq).body
			if tc.wantBody == "" {
				if len(body) != 0 {
					t.Errorf("body = %s, want none", body)
				}
				return
			}
			var got, want any
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("body %q is not JSON: %v", body, err)
			}
			if err := json.Unmarshal([]byte(tc.wantBody), &want); err != nil {
				t.Fatalf("wantBody is not JSON: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("body = %s, want %s", body, tc.wantBody)
			}
		})
	}
}

// The backend sends "" for an unset sort and null for an unset color.
func TestTaskListValueMethods(t *testing.T) {
	ctx := context.Background()
	const resp = `[{"title":"Червоний","value":"cervonii","color":null,"sort":"","selected":false},
		{"title":"Red","value":"red","color":"#FF4C51","sort":10,"selected":true}]`
	want := []task.ListValue{{Title: "Червоний", Value: "cervonii"}, {Title: "Red", Value: "red", Color: "#FF4C51", Sort: 10, Selected: true}}

	t.Run("GetTaskListValues", func(t *testing.T) {
		server, requests := recordingServer(t, resp)
		got, err := New("token", "", server.URL).GetTaskListValues(ctx, "colour")
		if err != nil {
			t.Fatalf("GetTaskListValues() error = %v", err)
		}
		if body := onlyRequest(t, requests(), "GET /tasks/v1/tasks/fields/lists/colour").body; len(body) != 0 {
			t.Errorf("body = %s, want none", body)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("GetTaskListValues() = %+v, want %+v", got, want)
		}
	})

	t.Run("CreateTaskListValues", func(t *testing.T) {
		server, requests := recordingServer(t, resp)
		got, err := New("token", "", server.URL).CreateTaskListValues(ctx, "colour", []task.ListValue{{Title: "Червоний", Value: "Червоний"}})
		if err != nil {
			t.Fatalf("CreateTaskListValues() error = %v", err)
		}
		body := onlyRequest(t, requests(), "POST /tasks/v1/tasks/fields/lists/colour").body
		if wantBody := `[{"title":"Червоний","value":"Червоний","color":"","sort":0,"selected":false}]`; string(body) != wantBody {
			t.Errorf("body = %s, want %s", body, wantBody)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("CreateTaskListValues() = %+v, want %+v", got, want)
		}
	})
}

// The response is a bare array; the backend sends "" for an unset field_section_id,
// entity_reference_id and sort.
func TestGetUserFieldsDecode(t *testing.T) {
	server, requests := recordingServer(t, `[
			{"name":"email","code":"email","entity_reference_id":"","type":"email","required":false,"editable":true,
			 "show":true,"hidden":false,"multiple":true,"system_field":true,"base_field":false,"field_section_id":1,
			 "sort":"","default_value":"","tooltip":"","display_in_tabs":false,"permissions":null,
			 "access":{"view":true,"edit":true}},
			{"name":"Favourite colour","code":"favourite_colour","entity_reference_id":"","type":"list","required":false,
			 "editable":true,"show":true,"hidden":false,"multiple":true,"system_field":false,"base_field":false,
			 "field_section_id":3,"sort":"","default_value":"","tooltip":"","display_in_tabs":false,
			 "permissions":{"view":{"all":true,"roles":[],"users":[]},"edit":{"all":false,"roles":[2],"users":[5,7]}},
			 "values":[
				{"title":"червоний","value":"chervoniy","color":"#9155FD","sort":10,"selected":false},
				{"title":"синій","value":"siniy","color":"#FF4C51","sort":20,"selected":false}
			 ],
			 "access":{"view":true,"edit":false}}
		]`)

	fields, err := New("token", "", server.URL).GetUserFields(context.Background())
	if err != nil {
		t.Fatalf("GetUserFields() error = %v", err)
	}
	onlyRequest(t, requests(), "GET /company/v1/custom_fields/users/fields")
	if len(fields) != 2 {
		t.Fatalf("len(fields) = %d, want 2", len(fields))
	}
	email, colour := fields[0], fields[1]
	if email.Code != "email" || !email.SystemField || email.FieldSectionId != 1 || email.Sort != 0 || email.EntityReferenceId != 0 {
		t.Errorf("fields[0] = %+v", email)
	}
	if email.Permissions != nil || email.Access == nil || !email.Access.Edit {
		t.Errorf("fields[0] Permissions = %v, Access = %v, want nil and edit allowed", email.Permissions, email.Access)
	}
	wantValue := user.ListValue{Title: "синій", Value: "siniy", Color: "#FF4C51", Sort: 20}
	if colour.FieldSectionId != 3 || len(colour.Values) != 2 || colour.Values[1] != wantValue {
		t.Errorf("fields[1] = %+v, want section 3 and Values[1] = %+v", colour, wantValue)
	}
	wantPerms := &user.FieldPermissions{
		View: user.FieldPermission{All: true, Roles: []int{}, Users: []int{}},
		Edit: user.FieldPermission{Roles: []int{2}, Users: []int{5, 7}},
	}
	if !reflect.DeepEqual(colour.Permissions, wantPerms) {
		t.Errorf("fields[1].Permissions = %+v, want %+v", colour.Permissions, wantPerms)
	}
	if colour.Access == nil || !colour.Access.View || colour.Access.Edit {
		t.Errorf("fields[1].Access = %v, want view only", colour.Access)
	}
}

// Custom fields come as top-level keys named by their code; an empty list field is "".
func TestGetUserCustomFieldValues(t *testing.T) {
	server, requests := recordingServer(t, `{
			"id":1,"patronymic":"","email":[{"id":"","type":"main","value":"john@example.com","main":true}],
			"active":true,"registered":true,"position":"Developer","birthday":498690000,
			"about_myself":"<p>Hi</p>","is_app_bot":false,"is_online":true,
			"favourite_colour":[{"title":"Blue","value":"blue","color":"#FF4C51","sort":20,"selected":true}],
			"vacation_days":"31","skills":"",
			"firstName":"John","lastName":"Doe","showBirthYear":true,"authUserId":922,"status":null,
			"phone":[],"departmentsIds":["29"],"roles":["OWNER"],"socialMedia":[],
			"emailInvitation":"","dateOfInvitation":""
		}`)

	u, err := New("token", "", server.URL).GetUser(context.Background(), 1)
	if err != nil {
		t.Fatalf("GetUser() error = %v", err)
	}
	onlyRequest(t, requests(), "GET /company/v1/users/1")
	if u.ID != 1 || u.FirstName != "John" || u.AboutMyself != "<p>Hi</p>" || len(u.Email) != 1 {
		t.Errorf("user = %+v", u)
	}
	if got := string(u.Raw["is_online"]); got != "true" {
		t.Errorf(`Raw["is_online"] = %q, want "true"`, got)
	}

	var colours []user.ListValue
	if ok, err := u.FieldValue("favourite_colour", &colours); !ok || err != nil {
		t.Fatalf("FieldValue(favourite_colour) = %v, %v; want true, nil", ok, err)
	}
	want := []user.ListValue{{Title: "Blue", Value: "blue", Color: "#FF4C51", Sort: 20, Selected: true}}
	if !reflect.DeepEqual(colours, want) {
		t.Errorf("favourite_colour = %+v, want %+v", colours, want)
	}
	var days string
	if ok, err := u.FieldValue("vacation_days", &days); !ok || err != nil || days != "31" {
		t.Errorf("FieldValue(vacation_days) = %v, %v, %q; want true, nil, \"31\"", ok, err, days)
	}
	for _, code := range []string{"skills", "status", "no_such_field"} {
		var v []user.ListValue
		if ok, err := u.FieldValue(code, &v); ok || err != nil || v != nil {
			t.Errorf("FieldValue(%s) = %v, %v, %v; want false, nil, nil", code, ok, err, v)
		}
	}
	var wrong string
	if ok, err := u.FieldValue("favourite_colour", &wrong); ok || err == nil {
		t.Errorf("FieldValue(favourite_colour) into a string = %v, %v; want false and an error", ok, err)
	}
}

func TestGetAllUsersKeepsRawPerUser(t *testing.T) {
	server, requests := recordingServer(t, `[{"id":1,"vacation_days":"31"},{"id":2,"vacation_days":"7"}]`)

	users, err := New("token", "", server.URL).GetAllUsers(context.Background())
	if err != nil {
		t.Fatalf("GetAllUsers() error = %v", err)
	}
	onlyRequest(t, requests(), "GET /company/v1/users/?show=all&list=all")
	var got []string
	for _, u := range users {
		var days string
		if _, err := u.FieldValue("vacation_days", &days); err != nil {
			t.Fatalf("user %d: FieldValue() error = %v", u.ID, err)
		}
		got = append(got, days)
	}
	if !reflect.DeepEqual(got, []string{"31", "7"}) {
		t.Errorf("vacation_days = %q, want [31 7]", got)
	}
}

func TestGetUsersSendsParams(t *testing.T) {
	server, requests := recordingServer(t, `{
			"data":[{"id":7,"firstName":"John","vacation_days":"31"}],
			"meta":{"current_page":2,"last_page":3,"per_page":1,"total":3}
		}`)

	params := url.Values{}
	params.Add("page", "2")
	params.Add("filters[filters][0][field]", "head")
	users, err := New("token", "", server.URL).GetUsers(context.Background(), params)
	if err != nil {
		t.Fatalf("GetUsers() error = %v", err)
	}
	onlyRequest(t, requests(), "GET /company/v1/users?"+params.Encode())
	if users.Meta.CurrentPage != 2 || users.Meta.LastPage != 3 || users.Meta.Total != 3 {
		t.Errorf("meta = %+v, want page 2 of 3, total 3", users.Meta)
	}
	if len(users.Data) != 1 || users.Data[0].ID != 7 || users.Data[0].FirstName != "John" {
		t.Fatalf("data = %+v, want user 7 John", users.Data)
	}
	var days string
	if ok, err := users.Data[0].FieldValue("vacation_days", &days); !ok || err != nil || days != "31" {
		t.Errorf("FieldValue(vacation_days) = %v, %v, %q; want true, nil, \"31\"", ok, err, days)
	}
}

func TestGetUsersWithoutParams(t *testing.T) {
	server, requests := recordingServer(t, `{"data":[],"meta":{}}`)

	if _, err := New("token", "", server.URL).GetUsers(context.Background(), nil); err != nil {
		t.Fatalf("GetUsers() error = %v", err)
	}
	onlyRequest(t, requests(), "GET /company/v1/users")
}

// With list=all the backend sends a bare array instead of a page.
func TestGetAllDepartments(t *testing.T) {
	server, requests := recordingServer(t, `[{"id":1,"name":"Sales"},{"id":29,"name":"Support"}]`)

	got, err := New("token", "", server.URL).GetAllDepartments(context.Background())
	if err != nil {
		t.Fatalf("GetAllDepartments() error = %v", err)
	}
	onlyRequest(t, requests(), "GET /company/v1/departments?list=all")
	if len(got) != 2 || got[0].ID != 1 || got[1].Name != "Support" {
		t.Errorf("departments = %+v, want Sales (1) and Support (29)", got)
	}
}

func TestGetEntityProductList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/crm/v1/static/entity-product-lists" {
			t.Errorf("request path = %q, want %q", r.URL.Path, "/crm/v1/static/entity-product-lists")
		}
		if got := r.URL.Query().Get("entity_type"); got != "deals" {
			t.Errorf("entity_type = %q, want %q", got, "deals")
		}
		if got := r.URL.Query().Get("entity_id"); got != "1072" {
			t.Errorf("entity_id = %q, want %q", got, "1072")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":5,"entity_type":"deals","entity_id":1072,"is_automatic_calculation":0,"amount_before_discount_and_tax":977500,"amount_discount":-534653,"amount_tax":284609,"amount_before_tax":1423044,"amount_total":1707653,"list_products":[{"id":8,"title":"Вентилятор 12","price":1173000,"currency":"UAH","quantity":1,"price_type_id":null,"measurement_unit_abbr":"pcs","discount_value":-4558,"discount_type":"relative","discount_price":0,"tax_rate":20,"is_tax_included":1,"amount":531956,"created_at":1789130148,"updated_at":1789130148,"product":null}]}`)
	}))
	defer server.Close()

	us := New("token", "", server.URL)
	productList, err := us.GetEntityProductList(context.Background(), "deals", 1072)
	if err != nil {
		t.Fatalf("GetEntityProductList() error = %v", err)
	}
	if productList.ID != 5 || productList.EntityType != "deals" || productList.EntityID != 1072 {
		t.Errorf("GetEntityProductList() = %+v", productList)
	}
	if len(productList.ListProducts) != 1 || productList.ListProducts[0].Title != "Вентилятор 12" {
		t.Errorf("ListProducts = %+v", productList.ListProducts)
	}
}

func TestCreateEntityListProduct(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("request method = %q, want %q", r.Method, http.MethodPost)
		}
		if r.URL.Path != "/crm/v1/static/list-products" {
			t.Errorf("request path = %q, want %q", r.URL.Path, "/crm/v1/static/list-products")
		}
		var request crm.CreateEntityListProductRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if request.Title != "кк" || request.EntityProductListID != 5 || request.TaxRate != nil {
			t.Errorf("request body = %+v", request)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":9,"title":"кк","price":0,"currency":"UAH","quantity":1,"price_type_id":null,"measurement_unit_abbr":"pcs","discount_value":0,"discount_type":"relative","discount_price":0,"tax_rate":null,"is_tax_included":0,"amount":0,"created_at":1789142588,"updated_at":1789142588,"product":null}`)
	}))
	defer server.Close()

	us := New("token", "", server.URL)
	product, err := us.CreateEntityListProduct(context.Background(), crm.CreateEntityListProductRequest{
		Currency:            "UAH",
		DiscountType:        "relative",
		MeasurementUnitAbbr: "pcs",
		Quantity:            1,
		Title:               "кк",
		EntityProductListID: 5,
	})
	if err != nil {
		t.Fatalf("CreateEntityListProduct() error = %v", err)
	}
	if product.ID != 9 || product.Title != "кк" || product.TaxRate != nil {
		t.Errorf("CreateEntityListProduct() = %+v", product)
	}
}

func TestDeleteEntityListProduct(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("request method = %q, want %q", r.Method, http.MethodDelete)
		}
		if r.URL.Path != "/crm/v1/static/list-products/9" {
			t.Errorf("request path = %q, want %q", r.URL.Path, "/crm/v1/static/list-products/9")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	us := New("token", "", server.URL)
	statusCode, err := us.DeleteEntityListProduct(context.Background(), 9)
	if err != nil {
		t.Fatalf("DeleteEntityListProduct() error = %v", err)
	}
	if statusCode != http.StatusNoContent {
		t.Errorf("DeleteEntityListProduct() status = %d, want %d", statusCode, http.StatusNoContent)
	}
}

// --- Characterization tests for doRequest/doRequest ---
func TestDoRawRetries5xxButNot4xx(t *testing.T) {
	cases := []struct {
		name         string
		status       int
		wantRequests int32
	}{
		{"5xx is retried up to defaultMaxRetries", http.StatusInternalServerError, defaultMaxRetries},
		{"4xx is not retried", http.StatusBadRequest, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&requests, 1)
				w.WriteHeader(tc.status)
			}))
			defer server.Close()

			us := New("token", "", server.URL, WithRetryBackoff(time.Millisecond, 5*time.Millisecond))
			_, statusCode, err := us.doRaw(context.Background(), us.buildURL("resource"), http.MethodGet, nil, nil)

			if err == nil {
				t.Error("doRaw() error = nil, want a non-2xx error")
			}
			if statusCode != tc.status {
				t.Errorf("statusCode = %d, want %d", statusCode, tc.status)
			}
			if got := atomic.LoadInt32(&requests); got != tc.wantRequests {
				t.Errorf("server received %d requests, want %d", got, tc.wantRequests)
			}
		})
	}
}

func TestDoRaw401RefreshFailureIsHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	// "token" has no dots, so UnmarshalTokenData rejects it before TokenRefresh ever
	// makes a network call. The 401 status and original request details are preserved
	// as an *HTTPError; the parse error is attached via Err.
	us := New("token", "", server.URL)
	_, statusCode, err := us.doRaw(context.Background(), us.buildURL("resource"), http.MethodGet, nil, nil)

	if statusCode != http.StatusUnauthorized {
		t.Errorf("statusCode = %d, want %d", statusCode, http.StatusUnauthorized)
	}
	var he *HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusUnauthorized {
		t.Fatalf("err = %v, want *HTTPError 401", err)
	}
	wantErr := "invalid JWT token format: expected 3 parts, got 1"
	if he.Err == nil || he.Err.Error() != wantErr {
		t.Errorf("err.Err = %v, want %q", he.Err, wantErr)
	}
}

// A refresh endpoint failure after a 401 is reported as a 401 *HTTPError on the original
// request, with the refresh error as its cause.
func TestDoRaw401RefreshHTTPFailureIsHTTPError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/auth/refresh_token") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	us := New(testJWT(t, testPortal), "", srv.URL)
	us.client = portalClient(srv)

	_, _, err := us.doRaw(context.Background(), us.buildURL(crm.VersionUrl, fmt.Sprintf(crm.FieldsUrl, "leads", "")), http.MethodGet, nil, nil)
	he, ok := err.(*HTTPError)
	if !ok || he.StatusCode != http.StatusUnauthorized || he.Method != http.MethodGet {
		t.Errorf("doRaw() err = %T %v, want *HTTPError 401 for the original request", err, err)
	}
	var cause *HTTPError
	if !errors.As(he.Err, &cause) || cause.StatusCode != http.StatusForbidden || cause.Method != http.MethodPost {
		t.Errorf("err.Err = %v, want the refresh's own *HTTPError (POST 403)", he.Err)
	}
}

func TestDoRawFinalNon2xxErrorText(t *testing.T) {
	const respBody = `{"message":"not found"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, respBody)
	}))
	defer server.Close()

	us := New("token", "", server.URL)
	url := us.buildURL("resource")
	body, statusCode, err := us.doRaw(context.Background(), url, http.MethodGet, nil, nil)

	if statusCode != http.StatusNotFound {
		t.Errorf("statusCode = %d, want %d", statusCode, http.StatusNotFound)
	}
	if string(body) != respBody {
		t.Errorf("body = %q, want %q", body, respBody)
	}
	wantErr := fmt.Sprintf("request failed: [%s] %s, status code: %d, response: %s", http.MethodGet, url, http.StatusNotFound, respBody)
	if err == nil || err.Error() != wantErr {
		t.Errorf("err = %v, want %q", err, wantErr)
	}
}

func TestHTTPErrorUnwrap(t *testing.T) {
	cause := errors.New("refresh failed")
	err := &HTTPError{Method: http.MethodGet, URL: "https://example.uspacy.ua/x", StatusCode: http.StatusUnauthorized, Err: cause}

	if !errors.Is(err, cause) {
		t.Error("errors.Is(err, cause) = false, want true")
	}
	wantText := "request failed: [GET] https://example.uspacy.ua/x, status code: 401, response: , cause: refresh failed"
	if err.Error() != wantText {
		t.Errorf("Error() = %q, want %q", err.Error(), wantText)
	}
}

// v1 returned a failed refresh's own error, and callers detect auth failures by its text
// (e.g. "status code: 403" + "unauthenticated"). The 401 *HTTPError must keep that text.
func TestRefreshFailureTextIncludesRefreshResponse(t *testing.T) {
	refreshServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Unauthenticated."}`)
	}))
	defer refreshServer.Close()
	mainServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer mainServer.Close()

	us := New(testJWT(t, testPortal), "", mainServer.URL)
	us.client = portalClient(refreshServer)
	_, err := us.GetFields(context.Background(), "leads")

	var he *HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusUnauthorized {
		t.Fatalf("err = %v, want a 401 *HTTPError", err)
	}
	text := strings.ToLower(err.Error())
	if !strings.Contains(text, "status code: 403") || !strings.Contains(text, "unauthenticated") {
		t.Errorf("Error() = %q, want the refresh response (status code: 403, Unauthenticated) in it", err.Error())
	}
}

// requestFailedAfterAttempts builds the error when no attempt got an HTTP response. Its
// ctx branch is reachable through doRequest only if ctx ends in the narrow window after
// the last attempt's failure has been checked, which can't be hit deterministically, so
// this test drives the helper directly.
func TestRequestFailedAfterAttempts(t *testing.T) {
	logs := map[string]*errorLog{
		"dial tcp: connection refused": {message: "dial tcp: connection refused", attempts: []int{1, 2, 3}},
	}
	wantDetails := "Error 'dial tcp: connection refused' on attempts: [1 2 3]\n"

	t.Run("several errors are listed in the order they first occurred", func(t *testing.T) {
		mixed := map[string]*errorLog{
			"z: reset":   {message: "z: reset", attempts: []int{1, 3}},
			"a: timeout": {message: "a: timeout", attempts: []int{2}},
		}
		want := "request failed (attempts: 3):\nError 'z: reset' on attempts: [1 3]\nError 'a: timeout' on attempts: [2]\n"
		for range 20 { // map order is random per iteration, so repeat to catch an unsorted loop
			if got := requestFailedAfterAttempts(context.Background(), 3, mixed).Error(); got != want {
				t.Fatalf("Error() = %q, want %q", got, want)
			}
		}
	})

	t.Run("ctx.Err() nil keeps the pre-context text and type", func(t *testing.T) {
		err := requestFailedAfterAttempts(context.Background(), defaultMaxRetries, logs)
		wantText := fmt.Sprintf("request failed (attempts: %d):\n%s", defaultMaxRetries, wantDetails)
		if err.Error() != wantText {
			t.Errorf("Error() = %q, want %q", err.Error(), wantText)
		}
		if errors.Unwrap(err) != nil {
			t.Errorf("Unwrap() = %v, want nil: no %%w chain when ctx.Err() is nil", errors.Unwrap(err))
		}
	})

	t.Run("canceled ctx is wrapped with %w", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := requestFailedAfterAttempts(ctx, defaultMaxRetries, logs)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled in its chain", err)
		}
		wantPrefix := fmt.Sprintf("request failed (attempts: %d):\n%scontext error: ", defaultMaxRetries, wantDetails)
		if !strings.HasPrefix(err.Error(), wantPrefix) {
			t.Errorf("Error() = %q, want prefix %q", err.Error(), wantPrefix)
		}
	})

	t.Run("expired deadline is reachable via errors.Is", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 0)
		defer cancel()
		<-ctx.Done()

		err := requestFailedAfterAttempts(ctx, defaultMaxRetries, logs)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
		}
	})
}

// --- Context-path tests for doRequest ---

func TestSleep(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	// An already-done ctx wins at every wait, including zero and negative ones (Retry-After: 0
	// or a negative value). Without the up-front check, select could pick an already-fired
	// timer over ctx.Done(), so repeat the call enough times to catch that.
	for _, d := range []time.Duration{0, -time.Second, time.Hour} {
		for i := 0; i < 200; i++ {
			if err := sleep(canceled, d); !errors.Is(err, context.Canceled) {
				t.Fatalf("sleep(canceled, %v) = %v, want context.Canceled", d, err)
			}
		}
	}

	// A live ctx with a non-positive wait returns nil at once.
	for _, d := range []time.Duration{0, -time.Second} {
		start := time.Now()
		if err := sleep(context.Background(), d); err != nil || time.Since(start) > 50*time.Millisecond {
			t.Fatalf("sleep(background, %v) = %v after %v, want nil at once", d, err, time.Since(start))
		}
	}

	// A live ctx waits the full d.
	start := time.Now()
	if err := sleep(context.Background(), 20*time.Millisecond); err != nil || time.Since(start) < 20*time.Millisecond {
		t.Fatalf("sleep(background, 20ms) = %v after %v, want nil after at least 20ms", err, time.Since(start))
	}

	// A ctx that ends mid-wait stops the wait with its own error.
	short, cancelShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelShort()
	start = time.Now()
	if err := sleep(short, time.Hour); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("sleep(deadline, 1h) = %v after %v, want context.DeadlineExceeded within 1s", err, time.Since(start))
	}
}

// testPortal is the domain of the test tokens. portalClient sends its requests to a test
// server, so they never leave the machine.
const testPortal = "portal.sdk-test.uspacy.tech"

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// portalClient trusts the certificate of the TLS test server and finds testPortal there.
func portalClient(srv *httptest.Server) *http.Client {
	client := *srv.Client()
	transport := client.Transport
	client.Transport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == testPortal {
			r = r.Clone(r.Context())
			r.URL.Host = srv.Listener.Addr().String()
		}
		return transport.RoundTrip(r)
	})
	return &client
}

// testJWT builds a syntactically valid but unsigned JWT whose payload sets the
// "domain" claim, which is all UnmarshalTokenData/tokenRefresh need from it.
func testJWT(t *testing.T, domain string) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"domain":%q}`, domain)))
	return header + "." + payload + ".sig"
}

func TestDoRawInternalRetryWaitCutShortBy502(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, "bad gateway")
	}))
	defer server.Close()

	us := New("token", "", server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, statusCode, err := us.doRequest(ctx, us.buildURL("resource"), http.MethodGet, nil, nil, true)
	elapsed := time.Since(start)

	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("err = %v, want *HTTPError", err)
	}
	if httpErr.StatusCode != http.StatusBadGateway {
		t.Errorf("HTTPError.StatusCode = %d, want %d", httpErr.StatusCode, http.StatusBadGateway)
	}
	if statusCode != http.StatusBadGateway {
		t.Errorf("statusCode = %d, want %d", statusCode, http.StatusBadGateway)
	}
	if elapsed >= time.Second {
		t.Errorf("took %v, want well under 1s (the backoff wait should be cut short by ctx)", elapsed)
	}
}

func TestDoRawInternalNeverAnsweringServerHonoursDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Block on the request's own context instead of never returning, so
		// srv.Close() below does not hang waiting for this handler to finish.
		<-r.Context().Done()
	}))
	defer server.Close()

	us := New("token", "", server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, _, err := us.doRequest(ctx, us.buildURL("resource"), http.MethodGet, nil, nil, true)
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
	}
	if elapsed >= time.Second {
		t.Errorf("took %v, want well under 1s", elapsed)
	}
}

// The domain claim is not verified, so only a Uspacy portal may get the refresh request.
func TestTokenRefreshOnlyAtUspacyPortals(t *testing.T) {
	for domain, allowed := range map[string]bool{
		"example.uspacy.ua":               true,
		"example.uspacy.com.ua":           true,
		"example.uspacy.com":              true,
		"example.uspacy.eu":               true,
		"example.uspacy.com.br":           true,
		"example.uspacy.pl":               true,
		"stage1.staging.uspacy.tech":      true,
		"Example.uspacy.ua":               true,
		"":                                false,
		"uspacy.ua":                       false,
		"example.com":                     false,
		"127.0.0.1:8080":                  false,
		"localhost":                       false,
		"exampleuspacy.ua":                false,
		"example.uspacy.ua.example.com":   false,
		"example.com/.uspacy.ua":          false,
		"example.com?a=.uspacy.ua":        false,
		"example.com#.uspacy.ua":          false,
		"example.uspacy.ua@example.com":   false,
		"example.uspacy.ua:8443":          false,
		"example.uspacy.ua\n.example.com": false,
	} {
		t.Run(domain, func(t *testing.T) {
			var asked []string
			us := New(testJWT(t, domain), "", "http://127.0.0.1")
			us.client = &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				asked = append(asked, r.URL.String())
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"jwt":"a.b.c"}`)), Request: r}, nil
			})}
			_, err := us.TokenRefresh(context.Background())

			if !allowed && (err == nil || len(asked) != 0) {
				t.Fatalf("err = %v, asked %q; want an error and no requests", err, asked)
			}
			if allowed && (err != nil || len(asked) != 1 || asked[0] != "https://"+domain+"/auth/v1/auth/refresh_token") {
				t.Fatalf("err = %v, asked %q; want a refresh at the portal", err, asked)
			}
		})
	}
}

func TestDoRawInternalTokenRefreshCarriesContext(t *testing.T) {
	// The refresh endpoint never answers; it must block on its own request's
	// context (not just never call w.Write) so refreshServer.Close() doesn't hang.
	refreshServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer refreshServer.Close()
	defer refreshServer.CloseClientConnections() // end the detached shared refresh now, not at the client timeout

	// The main server always answers 401, so doRequest always reaches the
	// refresh path.
	mainServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer mainServer.Close()

	// TokenRefresh always dials "https://"+jwt.Domain, so the refresh URL must
	// point at the TLS server, independently of mainHost.
	us := New(testJWT(t, testPortal), "", mainServer.URL)
	us.client = portalClient(refreshServer) // trust the TLS test server's certificate
	// A safety net, not the mechanism under test: ctx (200ms below) should always win this
	// race. Without it, a regression that stops carrying ctx into the refresh request would
	// hang this test until the whole run's -timeout, instead of failing it in a few seconds.
	us.client.Timeout = 2 * time.Second

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, statusCode, err := us.doRequest(ctx, us.buildURL("resource"), http.MethodGet, nil, nil, false)
	elapsed := time.Since(start)

	// ctx ends during the refresh itself, before it can fail or succeed, and no 429/5xx was
	// ever seen on the original request, so this is the done-context case (status 0), not a
	// refresh failure (which would carry the original request's 401).
	if statusCode != 0 {
		t.Errorf("statusCode = %d, want 0", statusCode)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded in its chain (the refresh request should abort with ctx)", err)
	}
	if elapsed >= time.Second {
		t.Errorf("took %v, want well under 1s: the refresh request must carry ctx instead of hanging for the client timeout", elapsed)
	}
}

// --- GetFields / GetEntity ---

func TestGetFieldsRequestAndDecode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("request method = %q, want %q", r.Method, http.MethodGet)
		}
		if r.URL.Path != "/crm/v1/entities/leads/fields" {
			t.Errorf("request path = %q, want %q", r.URL.Path, "/crm/v1/entities/leads/fields")
		}
		if got := r.Header.Get("Authorization"); got != "Bearer token" {
			t.Errorf("Authorization = %q, want %q", got, "Bearer token")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[
			{"code":"source","type":"list","values":[{"value":"ads","title":"Ads","active":false}]},
			{"code":"city","type":"list","dependency":{"id":3,"parent_field_code":"country"}}
		]}`)
	}))
	defer server.Close()

	us := New("token", "", server.URL)
	fields, err := us.GetFields(context.Background(), "leads")
	if err != nil {
		t.Fatalf("GetFields() error = %v", err)
	}
	if len(fields) != 2 {
		t.Fatalf("len(fields) = %d, want 2", len(fields))
	}
	if fields[0].Code != "source" || len(fields[0].Values) != 1 {
		t.Fatalf("fields[0] = %+v", fields[0])
	}
	if active := fields[0].Values[0].Active; active == nil || *active {
		t.Errorf("fields[0].Values[0].Active = %v, want a pointer to false", active)
	}
	if dep := fields[1].Dependency; dep == nil || dep.ID != 3 || dep.ParentFieldCode != "country" {
		t.Errorf("fields[1].Dependency = %+v, want {ID:3 ParentFieldCode:country}", dep)
	}
}

func TestGetEntityRawBody(t *testing.T) {
	const respBody = `{"id":5,"first_name":"Олена","phone":[{"value":"380664823817"}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("request method = %q, want %q", r.Method, http.MethodGet)
		}
		if r.URL.Path != "/crm/v1/entities/contacts/5" {
			t.Errorf("request path = %q, want %q", r.URL.Path, "/crm/v1/entities/contacts/5")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, respBody)
	}))
	defer server.Close()

	us := New("token", "", server.URL)
	body, err := us.GetEntity(context.Background(), "contacts", 5)
	if err != nil {
		t.Fatalf("GetEntity() error = %v", err)
	}
	if string(body) != respBody {
		t.Errorf("body = %q, want %q", body, respBody)
	}
}

// Both methods must normalize a final non-2xx answer to *HTTPError and must not retry a
// 4xx: same non-retry contract TestDoRawRetries5xxButNot4xx pins for the untyped methods.
func TestGetFieldsAndGetEntityHTTPErrorNoRetries(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var requests int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&requests, 1)
				w.WriteHeader(status)
			}))
			defer server.Close()
			us := New("token", "", server.URL)

			_, err := us.GetFields(context.Background(), "leads")
			var httpErr *HTTPError
			if !errors.As(err, &httpErr) {
				t.Fatalf("GetFields() error = %v, want *HTTPError", err)
			}
			if httpErr.StatusCode != status {
				t.Errorf("GetFields() HTTPError.StatusCode = %d, want %d", httpErr.StatusCode, status)
			}
			if got := atomic.LoadInt32(&requests); got != 1 {
				t.Errorf("GetFields(): server received %d requests, want 1 (no retries on %d)", got, status)
			}

			atomic.StoreInt32(&requests, 0)
			_, err = us.GetEntity(context.Background(), "contacts", 5)
			if !errors.As(err, &httpErr) {
				t.Fatalf("GetEntity() error = %v, want *HTTPError", err)
			}
			if httpErr.StatusCode != status {
				t.Errorf("GetEntity() HTTPError.StatusCode = %d, want %d", httpErr.StatusCode, status)
			}
			if got := atomic.LoadInt32(&requests); got != 1 {
				t.Errorf("GetEntity(): server received %d requests, want 1 (no retries on %d)", got, status)
			}
		})
	}
}

// A done context must stop both methods promptly instead of running out the client's
// 30s timeout, the same way it stops doRequest directly (see
// TestDoRawInternalNeverAnsweringServerHonoursDeadline).
func TestGetFieldsAndGetEntityDoneContextStops(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Block on the request's own context instead of never returning, so
		// srv.Close() below does not hang waiting for this handler to finish.
		<-r.Context().Done()
	}))
	defer server.Close()
	us := New("token", "", server.URL)

	t.Run("GetFields", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetFields(ctx, "leads")
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})

	t.Run("GetEntity", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetEntity(ctx, "contacts", 5)
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})
}

func TestGetFields401RefreshFailureSurfacesAsHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()

	// "token" has no dots, so UnmarshalTokenData rejects it before TokenRefresh ever makes
	// a network call, same setup as TestDoRaw401RefreshFailureReturnsRawError. That raw
	// refresh error must surface through GetFields as an *HTTPError, not unwrapped.
	us := New("token", "", server.URL)
	wantURL := us.buildURL(crm.VersionUrl, fmt.Sprintf(crm.FieldsUrl, "leads", ""))

	_, err := us.GetFields(context.Background(), "leads")

	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("GetFields() error = %v, want *HTTPError", err)
	}
	if httpErr.StatusCode != http.StatusUnauthorized {
		t.Errorf("StatusCode = %d, want %d", httpErr.StatusCode, http.StatusUnauthorized)
	}
	if httpErr.Method != http.MethodGet || httpErr.URL != wantURL {
		t.Errorf("Method/URL = %q %q, want %q %q", httpErr.Method, httpErr.URL, http.MethodGet, wantURL)
	}
	wantCauseText := "invalid JWT token format: expected 3 parts, got 1"
	if httpErr.Err == nil || httpErr.Err.Error() != wantCauseText {
		t.Errorf("httpErr.Err = %v, want %q", httpErr.Err, wantCauseText)
	}
	if !errors.Is(err, httpErr.Err) {
		t.Error("errors.Is(err, httpErr.Err) = false, want true: Unwrap should expose the raw refresh error")
	}
}

// A refresh request that never answers must still honour ctx: both methods report the
// context error, not a 401 *HTTPError, once ctx's deadline passes.
func TestGetFieldsAndGetEntityRefreshStallIsContextError(t *testing.T) {
	newClient := func() (*Uspacy, *httptest.Server, *httptest.Server) {
		// The refresh endpoint never answers; it must block on its own request's context
		// (not just never call w.Write) so refreshServer.Close() doesn't hang.
		refreshServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		mainServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		us := New(testJWT(t, testPortal), "", mainServer.URL)
		us.client = portalClient(refreshServer) // trust the TLS test server's certificate
		us.client.Timeout = 2 * time.Second
		return us, refreshServer, mainServer
	}

	t.Run("GetFields", func(t *testing.T) {
		us, refreshServer, mainServer := newClient()
		defer refreshServer.Close()
		defer refreshServer.CloseClientConnections() // end the detached shared refresh now, not at the client timeout
		defer mainServer.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetFields(ctx, "leads")
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
		}
		var he *HTTPError
		if errors.As(err, &he) {
			t.Errorf("err = %v, want no *HTTPError in the chain", err)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})

	t.Run("GetEntity", func(t *testing.T) {
		us, refreshServer, mainServer := newClient()
		defer refreshServer.Close()
		defer refreshServer.CloseClientConnections() // end the detached shared refresh now, not at the client timeout
		defer mainServer.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetEntity(ctx, "contacts", 5)
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
		}
		var he *HTTPError
		if errors.As(err, &he) {
			t.Errorf("err = %v, want no *HTTPError in the chain", err)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})
}

// Same shape as TestGetFieldsAndGetEntityRefreshStallIsContextError, but the caller
// cancels ctx instead of letting a deadline pass.
func TestGetFieldsAndGetEntityRefreshCancelIsContextError(t *testing.T) {
	newClient := func() (*Uspacy, *httptest.Server, *httptest.Server) {
		refreshServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		mainServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		us := New(testJWT(t, testPortal), "", mainServer.URL)
		us.client = portalClient(refreshServer)
		us.client.Timeout = 2 * time.Second
		return us, refreshServer, mainServer
	}

	t.Run("GetFields", func(t *testing.T) {
		us, refreshServer, mainServer := newClient()
		defer refreshServer.Close()
		defer refreshServer.CloseClientConnections() // end the detached shared refresh now, not at the client timeout
		defer mainServer.Close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(100*time.Millisecond, cancel)

		start := time.Now()
		_, err := us.GetFields(ctx, "leads")
		elapsed := time.Since(start)

		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled in its chain", err)
		}
		var he *HTTPError
		if errors.As(err, &he) {
			t.Errorf("err = %v, want no *HTTPError in the chain", err)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})

	t.Run("GetEntity", func(t *testing.T) {
		us, refreshServer, mainServer := newClient()
		defer refreshServer.Close()
		defer refreshServer.CloseClientConnections() // end the detached shared refresh now, not at the client timeout
		defer mainServer.Close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(100*time.Millisecond, cancel)

		start := time.Now()
		_, err := us.GetEntity(ctx, "contacts", 5)
		elapsed := time.Since(start)

		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled in its chain", err)
		}
		var he *HTTPError
		if errors.As(err, &he) {
			t.Errorf("err = %v, want no *HTTPError in the chain", err)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})
}

// A 429 seen before the 401 must still win when the retry that follows a successful-looking
// 401 handoff never completes because the refresh itself stalls past ctx: the done-context
// rule prefers a real HTTP error already on hand over the bare context error.
func TestGetFieldsAndGetEntityRefreshStallKeepsEarlier429(t *testing.T) {
	const respBody = "slow down"
	newClient := func() (*Uspacy, *httptest.Server, *httptest.Server) {
		refreshServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		var calls int32
		mainServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if atomic.AddInt32(&calls, 1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, respBody)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}))
		us := New(testJWT(t, testPortal), "", mainServer.URL)
		us.client = portalClient(refreshServer)
		us.client.Timeout = 2 * time.Second
		return us, refreshServer, mainServer
	}

	t.Run("GetFields", func(t *testing.T) {
		us, refreshServer, mainServer := newClient()
		defer refreshServer.Close()
		defer refreshServer.CloseClientConnections() // end the detached shared refresh now, not at the client timeout
		defer mainServer.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetFields(ctx, "leads")
		elapsed := time.Since(start)

		var he *HTTPError
		if !errors.As(err, &he) || he.StatusCode != http.StatusTooManyRequests || string(he.Body) != respBody {
			t.Fatalf("err = %v, want the 429 *HTTPError with body %q", err, respBody)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})

	t.Run("GetEntity", func(t *testing.T) {
		us, refreshServer, mainServer := newClient()
		defer refreshServer.Close()
		defer refreshServer.CloseClientConnections() // end the detached shared refresh now, not at the client timeout
		defer mainServer.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetEntity(ctx, "contacts", 5)
		elapsed := time.Since(start)

		var he *HTTPError
		if !errors.As(err, &he) || he.StatusCode != http.StatusTooManyRequests || string(he.Body) != respBody {
			t.Fatalf("err = %v, want the 429 *HTTPError with body %q", err, respBody)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})
}

// A response whose body never finishes arriving must still honour ctx: if an earlier attempt
// saw a 429, that *HTTPError wins over the bare context error once ctx ends mid-read.
func TestGetFieldsAndGetEntityBodyStallKeepsEarlier429(t *testing.T) {
	const respBody = "slow down"
	newServer := func() *httptest.Server {
		var calls int32
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if atomic.AddInt32(&calls, 1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, respBody)
				return
			}
			// Headers arrive (200), but the body itself never does.
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		}))
	}

	t.Run("GetFields", func(t *testing.T) {
		srv := newServer()
		defer srv.Close()
		us := New("token", "", srv.URL)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetFields(ctx, "leads")
		elapsed := time.Since(start)

		var he *HTTPError
		if !errors.As(err, &he) || he.StatusCode != http.StatusTooManyRequests || string(he.Body) != respBody {
			t.Fatalf("err = %v, want the 429 *HTTPError with body %q", err, respBody)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})

	t.Run("GetEntity", func(t *testing.T) {
		srv := newServer()
		defer srv.Close()
		us := New("token", "", srv.URL)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetEntity(ctx, "contacts", 5)
		elapsed := time.Since(start)

		var he *HTTPError
		if !errors.As(err, &he) || he.StatusCode != http.StatusTooManyRequests || string(he.Body) != respBody {
			t.Fatalf("err = %v, want the 429 *HTTPError with body %q", err, respBody)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})
}

// A response whose body never finishes arriving, with no earlier 429/5xx to fall back on,
// must report ctx's own error instead of the raw, unwrapped read error with status 0.
func TestGetFieldsAndGetEntityBodyStallIsContextError(t *testing.T) {
	newServer := func() *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		}))
	}

	t.Run("GetFields", func(t *testing.T) {
		srv := newServer()
		defer srv.Close()
		us := New("token", "", srv.URL)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetFields(ctx, "leads")
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
		}
		var he *HTTPError
		if errors.As(err, &he) {
			t.Errorf("err = %v, want no *HTTPError in the chain", err)
		}
		// abortedWhileWaiting's wrapping, not the raw, unwrapped read error: a plain
		// "context deadline exceeded" (io.ReadAll's error passed straight through) would
		// also satisfy errors.Is above, so the prefix is what actually distinguishes the
		// two.
		if !strings.HasPrefix(err.Error(), "request aborted: ") {
			t.Errorf("err = %q, want the \"request aborted: \" prefix", err)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})

	t.Run("GetEntity", func(t *testing.T) {
		srv := newServer()
		defer srv.Close()
		us := New("token", "", srv.URL)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetEntity(ctx, "contacts", 5)
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
		}
		var he *HTTPError
		if errors.As(err, &he) {
			t.Errorf("err = %v, want no *HTTPError in the chain", err)
		}
		if !strings.HasPrefix(err.Error(), "request aborted: ") {
			t.Errorf("err = %q, want the \"request aborted: \" prefix", err)
		}
		if elapsed >= time.Second {
			t.Errorf("took %v, want well under 1s", elapsed)
		}
	})
}

// --- Last-HTTP-error tracking on ctx ending, 3xx, and connection failures ---

func TestGetFields_CancelStopsRetrySleep(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := New("t", "", srv.URL).GetFields(ctx, "leads")
	var he *HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusBadGateway || time.Since(start) > time.Second {
		t.Fatalf("want *HTTPError 502 within 1s (no 3 s backoff), got %v after %v", err, time.Since(start))
	}
	if !strings.HasPrefix(he.Error(), "request failed: [GET] ") || !strings.Contains(he.Error(), "status code: 502, response: ") {
		t.Fatalf("error text changed: %q", he.Error())
	}
}

// Same shape as TestGetFields_CancelStopsRetrySleep, for GetEntity. The response body
// is non-empty so this also pins that the *HTTPError returned when ctx ends must carry the
// last 5xx response's real body, not an empty, synthesized one.
func TestGetEntity_CancelStopsRetrySleep(t *testing.T) {
	const respBody = "bad gateway"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, respBody)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := New("t", "", srv.URL).GetEntity(ctx, "contacts", 5)
	var he *HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusBadGateway || time.Since(start) > time.Second {
		t.Fatalf("want *HTTPError 502 within 1s (no 3 s backoff), got %v after %v", err, time.Since(start))
	}
	if string(he.Body) != respBody {
		t.Fatalf("HTTPError.Body = %q, want %q (the real 502 body, not a synthesized empty one)", he.Body, respBody)
	}
	if !strings.HasPrefix(he.Error(), "request failed: [GET] ") || !strings.Contains(he.Error(), "status code: 502, response: "+respBody) {
		t.Fatalf("error text changed: %q", he.Error())
	}
}

// A final 500 must also surface as *HTTPError from both context-aware methods, without
// waiting out the real ~3s backoff.
func TestGetFieldsAndGetEntity500IsHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	us := New("token", "", srv.URL)

	t.Run("GetFields", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := us.GetFields(ctx, "leads")
		var he *HTTPError
		if !errors.As(err, &he) || he.StatusCode != http.StatusInternalServerError {
			t.Fatalf("err = %v, want *HTTPError 500", err)
		}
		if time.Since(start) > time.Second {
			t.Errorf("took %v, want well under 1s", time.Since(start))
		}
	})

	t.Run("GetEntity", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := us.GetEntity(ctx, "contacts", 5)
		var he *HTTPError
		if !errors.As(err, &he) || he.StatusCode != http.StatusInternalServerError {
			t.Fatalf("err = %v, want *HTTPError 500", err)
		}
		if time.Since(start) > time.Second {
			t.Errorf("took %v, want well under 1s", time.Since(start))
		}
	})
}

// A 429 with a long Retry-After must not make the caller actually wait it out: ctx ending
// during that wait still returns the 429 *HTTPError with its body, in well under 1s.
func TestGetFieldsAndGetEntity429WithRetryAfterIsHTTPError(t *testing.T) {
	const respBody = "slow down"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "300")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, respBody)
	}))
	defer srv.Close()
	us := New("token", "", srv.URL)

	t.Run("GetFields", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := us.GetFields(ctx, "leads")
		var he *HTTPError
		if !errors.As(err, &he) || he.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("err = %v, want *HTTPError 429", err)
		}
		if string(he.Body) != respBody {
			t.Errorf("HTTPError.Body = %q, want %q", he.Body, respBody)
		}
		if time.Since(start) > time.Second {
			t.Errorf("took %v, want well under 1s (no 300s Retry-After wait)", time.Since(start))
		}
	})

	t.Run("GetEntity", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := us.GetEntity(ctx, "contacts", 5)
		var he *HTTPError
		if !errors.As(err, &he) || he.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("err = %v, want *HTTPError 429", err)
		}
		if string(he.Body) != respBody {
			t.Errorf("HTTPError.Body = %q, want %q", he.Body, respBody)
		}
		if time.Since(start) > time.Second {
			t.Errorf("took %v, want well under 1s (no 300s Retry-After wait)", time.Since(start))
		}
	})
}

// A closed server (connection refused on every attempt) with a short ctx must stop with the
// context error, not run out the client's 30s timeout or the real ~3s/~5s backoffs.
func TestGetFieldsAndGetEntityConnRefusedIsContextError(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close() // closed: every dial now fails with "connection refused"
	us := New("token", "", deadURL)

	t.Run("GetFields", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := us.GetFields(ctx, "leads")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
		}
		var he *HTTPError
		if errors.As(err, &he) {
			t.Errorf("err = %v, want no *HTTPError in the chain", err)
		}
		if time.Since(start) > time.Second {
			t.Errorf("took %v, want well under 1s", time.Since(start))
		}
	})

	t.Run("GetEntity", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := us.GetEntity(ctx, "contacts", 5)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
		}
		var he *HTTPError
		if errors.As(err, &he) {
			t.Errorf("err = %v, want no *HTTPError in the chain", err)
		}
		if time.Since(start) > time.Second {
			t.Errorf("took %v, want well under 1s", time.Since(start))
		}
	})
}

// Whatever the refresh endpoint answers with (a plain HTTP failure, here), GetFields
// and GetEntity must report a 401 *HTTPError for the original request and method/URL, with
// the refresh's own error as its cause — never the refresh's own status or URL directly. The
// A refresh endpoint failure after a 401 is reported as a 401 *HTTPError on the original
// request, with the refresh response as the cause, regardless of the refresh status code.
func TestGetFieldsAndGetEntityRefreshHTTPFailureIs401HTTPError(t *testing.T) {
	for _, refreshStatus := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(http.StatusText(refreshStatus), func(t *testing.T) {
			newClient := func() (*Uspacy, *httptest.Server) {
				srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/auth/refresh_token") {
						w.WriteHeader(refreshStatus)
						fmt.Fprint(w, "refresh rejected")
						return
					}
					w.WriteHeader(http.StatusUnauthorized)
				}))
				us := New(testJWT(t, testPortal), "", srv.URL)
				us.client = portalClient(srv)
				return us, srv
			}

			t.Run("GetFields", func(t *testing.T) {
				us, srv := newClient()
				defer srv.Close()
				wantURL := us.buildURL(crm.VersionUrl, fmt.Sprintf(crm.FieldsUrl, "leads", ""))
				ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
				defer cancel()

				_, err := us.GetFields(ctx, "leads")
				var he *HTTPError
				if !errors.As(err, &he) {
					t.Fatalf("err = %v, want *HTTPError", err)
				}
				if he.Method != http.MethodGet || he.URL != wantURL || he.StatusCode != http.StatusUnauthorized {
					t.Errorf("HTTPError = %+v, want Method=GET URL=%q StatusCode=401", he, wantURL)
				}
				var cause *HTTPError
				if !errors.As(he.Err, &cause) || cause.StatusCode != refreshStatus || cause.Method != http.MethodPost {
					t.Errorf("HTTPError.Err = %v, want the refresh's own *HTTPError with Method=POST StatusCode=%d", he.Err, refreshStatus)
				}
			})

			t.Run("GetEntity", func(t *testing.T) {
				us, srv := newClient()
				defer srv.Close()
				wantURL := us.buildURL(crm.VersionUrl, fmt.Sprintf(crm.EntityUrl, "contacts"), "5")
				ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
				defer cancel()

				_, err := us.GetEntity(ctx, "contacts", 5)
				var he *HTTPError
				if !errors.As(err, &he) {
					t.Fatalf("err = %v, want *HTTPError", err)
				}
				if he.Method != http.MethodGet || he.URL != wantURL || he.StatusCode != http.StatusUnauthorized {
					t.Errorf("HTTPError = %+v, want Method=GET URL=%q StatusCode=401", he, wantURL)
				}
				var cause *HTTPError
				if !errors.As(he.Err, &cause) || cause.StatusCode != refreshStatus || cause.Method != http.MethodPost {
					t.Errorf("HTTPError.Err = %v, want the refresh's own *HTTPError with Method=POST StatusCode=%d", he.Err, refreshStatus)
				}
			})

		})
	}
}

// A stale pre-refresh 401 must not resurface as the final answer when the retried request
// (after a successful refresh) then fails in flight because ctx ends. The result must be a
// context error, with no *HTTPError in its chain.
func TestGetFieldsAndGetEntityRefreshedRetryAbortedInFlight(t *testing.T) {
	newServer := func() *httptest.Server {
		var mainCalls int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/auth/refresh_token") {
				fmt.Fprint(w, `{"jwt":"a.b.c","refreshToken":"r"}`)
				return
			}
			if atomic.AddInt32(&mainCalls, 1) == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			<-r.Context().Done() // the retried request: hang until ctx ends
		}))
		return srv
	}

	t.Run("GetFields", func(t *testing.T) {
		srv := newServer()
		defer srv.Close()
		us := New(testJWT(t, testPortal), "", srv.URL)
		us.client = portalClient(srv)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetFields(ctx, "leads")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
		}
		var he *HTTPError
		if errors.As(err, &he) {
			t.Errorf("err = %v, want no *HTTPError in the chain (the stale pre-refresh 401 must not resurface)", err)
		}
		if time.Since(start) > time.Second {
			t.Errorf("took %v, want well under 1s", time.Since(start))
		}
	})

	t.Run("GetEntity", func(t *testing.T) {
		srv := newServer()
		defer srv.Close()
		us := New(testJWT(t, testPortal), "", srv.URL)
		us.client = portalClient(srv)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()

		start := time.Now()
		_, err := us.GetEntity(ctx, "contacts", 5)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded in its chain", err)
		}
		var he *HTTPError
		if errors.As(err, &he) {
			t.Errorf("err = %v, want no *HTTPError in the chain (the stale pre-refresh 401 must not resurface)", err)
		}
		if time.Since(start) > time.Second {
			t.Errorf("took %v, want well under 1s", time.Since(start))
		}
	})
}

// ctx ending during the LAST attempt's request — which runs no backoff sleep afterward — must
// still report the last 429/5xx seen, not fall through to a stale status left by a
// still-earlier attempt. Retry-After: 0 advances the first two (of defaultMaxRetries=3) attempts
// in about 0s so the test stays fast; the third and last attempt hangs until ctx ends.
func TestGetEntityLastAttemptInFlightAbortAfterEarlier429(t *testing.T) {
	var calls int32
	const respBody = "slow down"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) <= 2 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, respBody)
			return
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	us := New("token", "", srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := us.GetEntity(ctx, "contacts", 5)
	elapsed := time.Since(start)

	var he *HTTPError
	if !errors.As(err, &he) {
		t.Fatalf("err = %v, want *HTTPError", err)
	}
	if he.StatusCode != http.StatusTooManyRequests {
		t.Errorf("StatusCode = %d, want %d", he.StatusCode, http.StatusTooManyRequests)
	}
	if string(he.Body) != respBody {
		t.Errorf("Body = %q, want %q", he.Body, respBody)
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Errorf("server received %d requests, want 3 (all three attempts used)", got)
	}
	if elapsed > time.Second {
		t.Errorf("took %v, want well under 1s", elapsed)
	}
}

// Two 429s, then a refreshed 401 right before the last attempt, which is cut off in flight.
// The last real 429 must win over both the stale 401 and the bare ctx error: lastHTTPErr must
// track the outer loop's own attempts (not the 401 a successful refresh resolves), and the
// last attempt's own ctx check must still fire after a refresh mid-loop.
func TestGetEntityLastAttemptInFlightAfterRefreshed401(t *testing.T) {
	var calls int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/auth/refresh_token") {
			fmt.Fprint(w, `{"jwt":"a.b.c","refreshToken":"r"}`)
			return
		}
		switch n := atomic.AddInt32(&calls, 1); {
		case n <= 2:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, "slow down")
		case n == 3:
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, "stale")
		default:
			<-r.Context().Done()
		}
	}))
	defer srv.Close()
	us := New(testJWT(t, testPortal), "", srv.URL)
	us.client = portalClient(srv)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	_, err := us.GetEntity(ctx, "contacts", 5)
	var he *HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusTooManyRequests || string(he.Body) != "slow down" {
		t.Fatalf("err = %v, want the last 429 *HTTPError with its body", err)
	}
}

// A 502, then a later, non-last attempt is cut off in flight (ctx outlasts the first backoff).
// The real 502 must come back, body included, rather than the bare ctx error the sleep itself
// returned.
func TestGetEntity502ThenLaterAttemptInFlight(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, "bad gateway")
			return
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	_, err := New("token", "", srv.URL, WithRetryBackoff(10*time.Millisecond, 50*time.Millisecond)).GetEntity(ctx, "contacts", 5)
	var he *HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusBadGateway || string(he.Body) != "bad gateway" {
		t.Fatalf("err = %v, want the 502 *HTTPError with its body", err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("server received %d requests, want 2", got)
	}
}

// A final 3xx is reported as an *HTTPError by every method.
func Test3xxIsHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusFound) // no Location header
	}))
	defer srv.Close()
	us := New("token", "", srv.URL)

	_, err := us.GetFields(context.Background(), "leads")
	var he *HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusFound {
		t.Errorf("GetFields() err = %v, want *HTTPError 302", err)
	}

	_, err = us.GetEntity(context.Background(), "contacts", 5)
	if !errors.As(err, &he) || he.StatusCode != http.StatusFound {
		t.Errorf("GetEntity() err = %v, want *HTTPError 302", err)
	}

	_, _, err = us.doRaw(context.Background(), us.buildURL("resource"), http.MethodGet, nil, nil)
	if !errors.As(err, &he) || he.StatusCode != http.StatusFound {
		t.Errorf("doRaw() err = %v, want *HTTPError 302", err)
	}
}

// Characterization: a 429 with Retry-After: 0 lets all defaultMaxRetries attempts run almost
// immediately; pins the exact final error text and request count for the non-context path,
// which the context-aware retry/backoff changes must not touch.
func TestDoRaw429RetryAfterZeroFinalErrorText(t *testing.T) {
	var requests int32
	const respBody = "slow down"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, respBody)
	}))
	defer server.Close()

	us := New("token", "", server.URL)
	url := us.buildURL("resource")
	body, statusCode, err := us.doRaw(context.Background(), url, http.MethodGet, nil, nil)

	if statusCode != http.StatusTooManyRequests {
		t.Errorf("statusCode = %d, want %d", statusCode, http.StatusTooManyRequests)
	}
	if string(body) != respBody {
		t.Errorf("body = %q, want %q", body, respBody)
	}
	wantErr := fmt.Sprintf("request failed: [%s] %s, status code: %d, response: %s", http.MethodGet, url, http.StatusTooManyRequests, respBody)
	if err == nil || err.Error() != wantErr {
		t.Errorf("err = %v, want %q", err, wantErr)
	}
	if got := atomic.LoadInt32(&requests); got != defaultMaxRetries {
		t.Errorf("server received %d requests, want %d", got, defaultMaxRetries)
	}
}

// Regression for the lastStatusCode field removed from Uspacy: GetFields and GetEntity
// running in parallel on one shared *Uspacy must not race on shared state. Meaningful under
// go test -race.
func TestGetFieldsAndGetEntityParallelNoRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[]}`)
	}))
	defer srv.Close()
	us := New("token", "", srv.URL)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = us.GetFields(context.Background(), "leads")
	}()
	go func() {
		defer wg.Done()
		_, _ = us.GetEntity(context.Background(), "contacts", 5)
	}()
	wg.Wait()
}

// --- request options, transport retries, shared token refresh ---

// countingTransport counts round trips, including ones that never reach a server.
type countingTransport struct {
	n  atomic.Int32
	rt http.RoundTripper
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.rt.RoundTrip(r)
}

func TestRequestOptionsKeepContentTypeAndReplaceHeaders(t *testing.T) {
	type seen struct {
		contentType string
		auth        []string
		trace       string
	}
	got := make(chan seen, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- seen{r.Header.Get("Content-Type"), r.Header.Values("Authorization"), r.Header.Get("X-Trace")}
		fmt.Fprint(w, `{"id":1}`)
	}))
	defer server.Close()
	us := New("token", "", server.URL)

	if _, _, err := us.CreateEntity(context.Background(), "leads", map[string]any{"x": 1},
		WithHeader("X-Trace", "1"), WithHeader("Authorization", "Bearer other")); err != nil {
		t.Fatalf("CreateEntity() error = %v", err)
	}
	s := <-got
	if s.contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json even with request options", s.contentType)
	}
	if len(s.auth) != 1 || s.auth[0] != "Bearer other" {
		t.Errorf("Authorization = %q, want a single overridden value", s.auth)
	}
	if s.trace != "1" {
		t.Errorf("X-Trace = %q, want 1", s.trace)
	}

	// Form bodies are encoded for their own Content-Type (multipart: with its boundary),
	// so a Content-Type option must not replace it.
	if _, err := us.CreateFile(context.Background(), "leads", "1",
		map[string]io.ReadCloser{"a.txt": io.NopCloser(strings.NewReader("x"))},
		WithHeader("X-Trace", "2"), WithHeader("Content-Type", "application/json")); err != nil {
		t.Fatalf("CreateFile() error = %v", err)
	}
	s = <-got
	if !strings.HasPrefix(s.contentType, "multipart/form-data; boundary=") || s.trace != "2" {
		t.Errorf("CreateFile headers = %+v, want multipart Content-Type with boundary and X-Trace 2", s)
	}

	if _, err := us.doPostEncodedForm(context.Background(), us.buildURL("tasks"), url.Values{"a": {"1"}},
		WithHeader("Content-Type", "application/json")); err != nil {
		t.Fatalf("doPostEncodedForm() error = %v", err)
	}
	if s = <-got; s.contentType != "application/x-www-form-urlencoded" {
		t.Errorf("form Content-Type = %q, want application/x-www-form-urlencoded", s.contentType)
	}
}

// A POST that timed out after it was sent may already have been applied, so it must not
// be sent again; an idempotent GET still is.
func TestTransportTimeoutRetriesOnlyIdempotent(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-time.After(time.Second):
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	us := New("token", "", server.URL,
		WithHTTPClient(&http.Client{Timeout: 50 * time.Millisecond}),
		WithRetryBackoff(time.Millisecond, time.Millisecond))

	_, _, err := us.CreateEntity(context.Background(), "leads", map[string]any{"x": 1})
	if err == nil || !strings.HasPrefix(err.Error(), "request failed (attempts: 1):") {
		t.Fatalf("CreateEntity() error = %v, want a timeout after 1 attempt", err)
	}
	if got := hits.Load(); got != 1 {
		t.Errorf("POST reached the server %d times, want 1", got)
	}

	hits.Store(0)
	if _, err := us.GetEntity(context.Background(), "leads", 1); err == nil {
		t.Fatal("GetEntity() error = nil, want a timeout")
	}
	if got := hits.Load(); got != defaultMaxRetries {
		t.Errorf("GET reached the server %d times, want %d", got, defaultMaxRetries)
	}
}

// A POST whose connection was never established cannot have been applied, so it is retried.
func TestTransportDialErrorRetriesPost(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	addr := server.URL
	server.Close()

	ct := &countingTransport{rt: http.DefaultTransport}
	us := New("token", "", addr, WithHTTPClient(&http.Client{Transport: ct}), WithRetryBackoff(time.Millisecond, time.Millisecond))
	if _, _, err := us.CreateEntity(context.Background(), "leads", map[string]any{"x": 1}); err == nil {
		t.Fatal("CreateEntity() error = nil, want connection refused")
	}
	if got := ct.n.Load(); got != defaultMaxRetries {
		t.Errorf("round trips = %d, want %d", got, defaultMaxRetries)
	}
}

// One caller giving up must not fail the shared refresh for another caller still waiting.
func TestSharedRefreshSurvivesFirstCallerCancel(t *testing.T) {
	var refreshHits atomic.Int32
	refreshStarted := make(chan struct{})
	release := make(chan struct{})
	var newJWT string
	refreshServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refreshHits.Add(1) == 1 {
			close(refreshStarted)
		}
		<-release
		fmt.Fprintf(w, `{"jwt":%q,"refreshToken":"r2"}`, newJWT)
	}))
	defer refreshServer.Close()
	newJWT = testJWT(t, "new."+testPortal)

	mainServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != tokenPrefix+newJWT {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"data":[]}`)
	}))
	defer mainServer.Close()

	us := New(testJWT(t, testPortal), "", mainServer.URL)
	us.client = portalClient(refreshServer)

	ctxA, cancelA := context.WithCancel(context.Background())
	errA := make(chan error, 1)
	go func() { _, err := us.GetFields(ctxA, "leads"); errA <- err }()
	<-refreshStarted

	errB := make(chan error, 1)
	go func() { _, err := us.GetFields(context.Background(), "leads"); errB <- err }()
	time.Sleep(100 * time.Millisecond) // let B join the refresh in flight
	cancelA()
	if err := <-errA; !errors.Is(err, context.Canceled) {
		t.Errorf("caller A error = %v, want context.Canceled", err)
	}
	close(release)

	if err := <-errB; err != nil {
		t.Errorf("caller B error = %v, want nil: A's cancel must not fail the shared refresh", err)
	}
	if got := refreshHits.Load(); got != 1 {
		t.Errorf("refresh requests = %d, want 1", got)
	}
	if _, refresh := us.Tokens(); refresh != "r2" {
		t.Errorf("Tokens() refresh = %q, want r2", refresh)
	}
}

// The refresh endpoint must get the refresh token, not the (possibly expired) access token,
// and both new tokens must be visible through Tokens.
func TestRefreshSendsRefreshTokenAndUpdatesTokens(t *testing.T) {
	refreshAuth := make(chan string, 1)
	var newJWT string
	refreshServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshAuth <- r.Header.Get("Authorization")
		fmt.Fprintf(w, `{"jwt":%q,"refreshToken":"refresh-2"}`, newJWT)
	}))
	defer refreshServer.Close()
	newJWT = testJWT(t, "new."+testPortal)

	mainServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != tokenPrefix+newJWT {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"data":[]}`)
	}))
	defer mainServer.Close()

	us := New(testJWT(t, testPortal), "Bearer refresh-1", mainServer.URL)
	us.client = portalClient(refreshServer)
	if _, err := us.GetFields(context.Background(), "leads"); err != nil {
		t.Fatalf("GetFields() error = %v", err)
	}
	if got := <-refreshAuth; got != "Bearer refresh-1" {
		t.Errorf("refresh Authorization = %q, want the refresh token", got)
	}
	if access, refresh := us.Tokens(); access != newJWT || refresh != "refresh-2" {
		t.Errorf("Tokens() = %q, %q, want the refreshed pair", access, refresh)
	}
}

// A 401 for a token that has already been replaced retries with the new token instead of
// refreshing again. "token" is not a JWT, so any refresh attempt would fail.
func TestTokenRefreshSkipsWhenTokenAlreadyChanged(t *testing.T) {
	us := New("token", "", "http://unused.invalid")
	got, err := us.tokenRefresh(context.Background(), "older-token")
	if err != nil || got != "token" {
		t.Fatalf("tokenRefresh(stale) = %q, %v, want the current token and no refresh", got, err)
	}
	if _, err := us.TokenRefresh(context.Background()); err == nil {
		t.Error("TokenRefresh() error = nil, want a forced refresh attempt that fails on the non-JWT token")
	}
}

// WithoutTokenRefresh returns a 401 as it is, sent once and with no refresh request, while
// an explicit TokenRefresh still reaches the refresh endpoint.
func TestWithoutTokenRefreshReturns401(t *testing.T) {
	// The handlers run on the servers' goroutines; each request is recorded, so a retried
	// or repeated one shows up in the list.
	var (
		mu        sync.Mutex
		calls     []string
		refreshes []string
	)
	record := func(list *[]string, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		*list = append(*list, r.Method+" "+r.URL.Path)
	}
	requests := func(list *[]string) []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), *list...)
	}

	var newJWT string
	refreshServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(&refreshes, r)
		fmt.Fprintf(w, `{"jwt":%q}`, newJWT)
	}))
	defer refreshServer.Close()
	newJWT = testJWT(t, "new."+testPortal)

	mainServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(&calls, r)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer mainServer.Close()

	us := New(testJWT(t, testPortal), "", mainServer.URL, WithoutTokenRefresh())
	us.client = portalClient(refreshServer)
	_, err := us.GetFields(context.Background(), "leads")

	var he *HTTPError
	if !errors.As(err, &he) || he.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GetFields() error = %v, want a 401 *HTTPError", err)
	}
	if got := requests(&calls); len(got) != 1 {
		t.Errorf("requests = %q, want exactly one", got)
	}
	if got := requests(&refreshes); len(got) != 0 {
		t.Fatalf("refresh requests = %q, want none", got)
	}

	if _, err := us.TokenRefresh(context.Background()); err != nil {
		t.Fatalf("TokenRefresh() error = %v", err)
	}
	const want = "POST /auth/v1/auth/refresh_token"
	if got := requests(&refreshes); len(got) != 1 || got[0] != want {
		t.Errorf("refresh requests after TokenRefresh() = %q, want [%q]", got, want)
	}
}

func TestDecodeJSON(t *testing.T) {
	type item struct {
		ID int `json:"id"`
	}

	reqErr := errors.New("request failed")
	if v, err := decodeJSON[item]([]byte(`{"id":1}`), reqErr); err != reqErr || v.ID != 0 {
		t.Errorf("decodeJSON(body, reqErr) = %+v, %v, want zero value and the request error", v, err)
	}
	if v, err := decodeJSON[item]([]byte(`{"id":7}`), nil); err != nil || v.ID != 7 {
		t.Errorf("decodeJSON(valid) = %+v, %v, want {ID:7}, nil", v, err)
	}
	var syntaxErr *json.SyntaxError
	if _, err := decodeJSON[item]([]byte(`{`), nil); !errors.As(err, &syntaxErr) {
		t.Errorf("decodeJSON(invalid) error = %v, want *json.SyntaxError", err)
	}
	if v, err := decodeJSON[[]item]([]byte(`[{"id":1},{"id":2}]`), nil); err != nil || len(v) != 2 {
		t.Errorf("decodeJSON[[]item] = %+v, %v, want two items", v, err)
	}
}

func TestNextBackoffNoOverflow(t *testing.T) {
	cases := []struct {
		base, max time.Duration
		attempt   int
	}{
		{3 * time.Second, 30 * time.Second, 1000},
		{time.Hour, math.MaxInt64, 100},
		{time.Minute, time.Second, 0}, // base above max is capped
	}
	for _, c := range cases {
		us := New("token", "", "", WithRetryBackoff(c.base, c.max))
		d := us.nextBackoff(c.attempt, 0, false)
		if d < c.max/2 || d > c.max {
			t.Errorf("nextBackoff(base=%v, max=%v, attempt=%d) = %v, want in [max/2, max]", c.base, c.max, c.attempt, d)
		}
	}
}

// Every method that sends a request must accept request options, so a new option works
// everywhere without changing signatures again.
func TestRequestMethodsAcceptRequestOptions(t *testing.T) {
	ctxType := reflect.TypeOf((*context.Context)(nil)).Elem()
	optsType := reflect.TypeOf([]RequestOption(nil))
	exempt := map[string]bool{"TokenRefresh": true}

	typ := reflect.TypeOf(&Uspacy{})
	for i := 0; i < typ.NumMethod(); i++ {
		m := typ.Method(i)
		ft := m.Type // receiver is In(0)
		if exempt[m.Name] || ft.NumIn() < 2 || ft.In(1) != ctxType {
			continue
		}
		if !ft.IsVariadic() || ft.In(ft.NumIn()-1) != optsType {
			t.Errorf("%s does not accept opts ...RequestOption as its last parameter", m.Name)
		}
	}
}

func TestWithQuery(t *testing.T) {
	if got := withQuery("https://h/leads", nil); got != "https://h/leads" {
		t.Errorf("withQuery(nil) = %q, want no query", got)
	}
	if got := withQuery("https://h/leads", url.Values{"page": {"2"}, "a": {"b c"}}); got != "https://h/leads?a=b+c&page=2" {
		t.Errorf("withQuery(params) = %q, want an encoded query", got)
	}
}

// A list method called with nil params must not send a trailing "?".
func TestListMethodsWithoutParamsSendNoQuery(t *testing.T) {
	requestURI := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestURI <- r.RequestURI
		fmt.Fprint(w, `{"data":[]}`)
	}))
	defer server.Close()

	if _, err := New("token", "", server.URL).GetLeads(context.Background(), nil); err != nil {
		t.Fatalf("GetLeads() error = %v", err)
	}
	if got := <-requestURI; got != "/crm/v1/entities/leads" {
		t.Errorf("request URI = %q, want /crm/v1/entities/leads", got)
	}
}

func TestGetTasksWithFilters(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("status") != "open" {
			t.Errorf("query = %q, want status=open", r.URL.RawQuery)
		}
		fmt.Fprint(w, `{"data":[{"id":1,"title":"a"},{"id":2}],"meta":{"total":2}}`)
	}))
	defer server.Close()

	tasks, err := New("token", "", server.URL).GetTasksWithFilters(context.Background(), url.Values{"status": {"open"}})
	if err != nil {
		t.Fatalf("GetTasksWithFilters() error = %v", err)
	}
	if len(tasks) != 2 || tasks[0]["title"] != "a" || tasks[1]["id"] != float64(2) {
		t.Errorf("tasks = %v, want the two maps from data", tasks)
	}
}

func TestDeleteFilesByEntityIdQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodDelete || q.Get("entityType") != "a&b" || q.Get("entityId") != "42" {
			t.Errorf("request = %s %s, want DELETE with entityType=a&b and entityId=42", r.Method, r.URL)
		}
	}))
	defer server.Close()
	if _, err := New("token", "", server.URL).DeleteFilesByEntityId(context.Background(), "a&b", 42); err != nil {
		t.Fatalf("DeleteFilesByEntityId() error = %v", err)
	}
}
