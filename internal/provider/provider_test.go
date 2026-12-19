package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/TheseusInstitute/tf-hindsight/internal/client"
)

const testKey = "s3cret-key-value"

// fake is the slice of Hindsight the provider uses: PUT, DELETE and the
// config GET and PATCH, with PATCH merging shallowly as Hindsight does.
type fake struct {
	mu      sync.Mutex
	banks   map[string]map[string]json.RawMessage
	patches []map[string]json.RawMessage
	deletes int
}

func newFake(t *testing.T) (*fake, *client.Client) {
	f := &fake{banks: map[string]map[string]json.RawMessage{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, client.New(srv.URL+"/", testKey, srv.Client())
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+testKey {
		http.Error(w, `{"detail":"unauthorized"}`, 401)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/v1/default/banks/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	bank, sub, _ := strings.Cut(rest, "/")
	body, _ := io.ReadAll(r.Body)
	over, exists := f.banks[bank]
	switch {
	case sub == "" && r.Method == http.MethodPut:
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		if !exists {
			over = map[string]json.RawMessage{}
			f.banks[bank] = over
		}
		if v, ok := req["enable_observations"]; ok {
			b, _ := json.Marshal(v)
			over["enable_observations"] = b
		}
		_, _ = w.Write([]byte(`{"bank_id":"` + bank + `"}`))
	case sub == "" && r.Method == http.MethodDelete:
		f.deletes++
		if !exists {
			http.Error(w, `{"detail":"no bank"}`, 404)
			return
		}
		delete(f.banks, bank)
		_, _ = w.Write([]byte(`{"success":true}`))
	case sub == "config" && r.Method == http.MethodGet:
		if !exists {
			http.Error(w, `{"detail":"Bank not found"}`, 404)
			return
		}
		f.writeConfig(w, bank)
	case sub == "config" && r.Method == http.MethodPatch:
		var req struct {
			Updates map[string]json.RawMessage `json:"updates"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, `{"detail":"bad body"}`, 422)
			return
		}
		if !exists {
			over = map[string]json.RawMessage{}
			f.banks[bank] = over
		}
		f.patches = append(f.patches, req.Updates)
		for k, v := range req.Updates {
			if string(v) == "null" {
				delete(over, k)
			} else {
				over[k] = v
			}
		}
		f.writeConfig(w, bank)
	default:
		http.Error(w, `{"detail":"method"}`, 405)
	}
}

func (f *fake) writeConfig(w http.ResponseWriter, bank string) {
	b, _ := json.Marshal(map[string]any{"bank_id": bank, "config": map[string]any{}, "overrides": f.banks[bank]})
	_, _ = w.Write(b)
}

func schemaOf(t *testing.T, r resource.Resource) tfsdk.State {
	var resp resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &resp)
	s := resp.Schema
	return tfsdk.State{Schema: s, Raw: tftypes.NewValue(s.Type().TerraformType(context.Background()), nil)}
}

func strMap(t *testing.T, m map[string]string) types.Map {
	v, d := types.MapValueFrom(context.Background(), types.StringType, m)
	if d.HasError() {
		t.Fatal(d)
	}
	return v
}

func TestClientErrorsNeverCarryTheKey(t *testing.T) {
	_, c := newFake(t)
	_, err := c.GetConfig(context.Background(), "missing")
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("want a 404 error without the key, got %v", err)
	}
	if !strings.Contains(err.Error(), "404") {
		t.Fatalf("want the status in the error, got %v", err)
	}
	bad := client.New("http://127.0.0.1:1", testKey, nil)
	_, err = bad.GetConfig(context.Background(), "b")
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("connection error leaked the key or did not fail: %v", err)
	}
}

func TestReconcileShowsControlPanelDrift(t *testing.T) {
	state := map[string]string{
		"retain_mission":      `"keep decisions"`,
		"entity_labels":       `[{"key":"a","values":[1,2]}]`,
		"enable_observations": `true`,
	}
	server := map[string]json.RawMessage{
		"retain_mission":    json.RawMessage(`"edited in the panel"`),
		"entity_labels":     json.RawMessage(`[ {"values": [1.0, 2], "key": "a"} ]`),
		"retain_chunk_size": json.RawMessage(`3000`),
	}
	managed, unmanaged, err := reconcile(state, server)
	if err != nil {
		t.Fatal(err)
	}
	if managed["retain_mission"] != `"edited in the panel"` {
		t.Errorf("a changed value must come back as the server's: %q", managed["retain_mission"])
	}
	if managed["entity_labels"] != state["entity_labels"] {
		t.Errorf("an equal value in other formatting must keep the state text: %q", managed["entity_labels"])
	}
	if _, ok := managed["enable_observations"]; ok {
		t.Errorf("a key cleared on the server must drop out of state")
	}
	if unmanaged["retain_chunk_size"] != "3000" || len(unmanaged) != 1 {
		t.Errorf("unmanaged = %v", unmanaged)
	}
}

func TestBuildPatchClearsDroppedKeysOnly(t *testing.T) {
	p := buildPatch(map[string]string{"a": `1`, "b": `2`}, map[string]string{"a": `3`, "c": `"x"`})
	got, _ := json.Marshal(p)
	if string(got) != `{"a":3,"b":null,"c":"x"}` {
		t.Fatalf("patch = %s", got)
	}
}

func TestValidateValue(t *testing.T) {
	for _, ok := range []string{`"text"`, `3`, `true`, `[]`, `{"a":1}`} {
		if err := validateValue("k", ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{`null`, `plain text`, ``, `{"a":`} {
		if err := validateValue("k", bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestDestroyGuardDefaultsToRefuse(t *testing.T) {
	for _, v := range []types.Bool{types.BoolNull(), types.BoolUnknown(), types.BoolValue(false)} {
		if destroyAllowed("b", v) == nil {
			t.Errorf("%v let a destroy through", v)
		}
	}
	if destroyAllowed("b", types.BoolValue(true)) != nil {
		t.Error("true refused")
	}
}

func TestBankDeleteRefusedWithoutAllowDestroy(t *testing.T) {
	f, c := newFake(t)
	f.banks["example-test"] = map[string]json.RawMessage{}
	r := &bankResource{client: c}
	st := schemaOf(t, r)
	ctx := context.Background()
	if d := st.Set(ctx, bankModel{ID: types.StringValue("example-test"), BankID: types.StringValue("example-test"), EnableObservationsOnCreate: types.BoolValue(true), AllowDestroy: types.BoolValue(false)}); d.HasError() {
		t.Fatal(d)
	}
	var resp resource.DeleteResponse
	r.Delete(ctx, resource.DeleteRequest{State: st}, &resp)
	if !resp.Diagnostics.HasError() || f.deletes != 0 {
		t.Fatalf("delete went through: diags %v, deletes %d", resp.Diagnostics, f.deletes)
	}
}

func TestBankCreateRefusesExistingAndCreatesMissing(t *testing.T) {
	f, c := newFake(t)
	f.banks["taken"] = map[string]json.RawMessage{}
	r := &bankResource{client: c}
	ctx := context.Background()
	for _, tc := range []struct {
		bank    string
		wantErr bool
	}{{"taken", true}, {"fresh", false}} {
		plan := schemaOf(t, r)
		_ = plan.Set(ctx, bankModel{ID: types.StringUnknown(), BankID: types.StringValue(tc.bank), EnableObservationsOnCreate: types.BoolValue(true), AllowDestroy: types.BoolValue(false)})
		resp := resource.CreateResponse{State: schemaOf(t, r)}
		r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan{Schema: plan.Schema, Raw: plan.Raw}}, &resp)
		if resp.Diagnostics.HasError() != tc.wantErr {
			t.Fatalf("%s: diags %v", tc.bank, resp.Diagnostics)
		}
	}
	if string(f.banks["fresh"]["enable_observations"]) != "true" {
		t.Fatalf("fresh bank: %v", f.banks["fresh"])
	}
}

func TestBankConfigLifecycle(t *testing.T) {
	f, c := newFake(t)
	ctx := context.Background()
	f.banks["example-helper"] = map[string]json.RawMessage{"retain_chunk_size": json.RawMessage(`3000`)}
	r := &bankConfigResource{client: c}

	// Create: every planned key is sent, and the other override is reported.
	plan := schemaOf(t, r)
	_ = plan.Set(ctx, bankConfigModel{ID: types.StringUnknown(), BankID: types.StringValue("example-helper"),
		Overrides:          strMap(t, map[string]string{"retain_mission": `"keep decisions"`, "enable_observations": `true`}),
		UnmanagedOverrides: types.MapUnknown(types.StringType)})
	cresp := resource.CreateResponse{State: schemaOf(t, r)}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan{Schema: plan.Schema, Raw: plan.Raw}}, &cresp)
	if cresp.Diagnostics.HasError() {
		t.Fatal(cresp.Diagnostics)
	}
	var got bankConfigModel
	_ = cresp.State.Get(ctx, &got)
	if u := got.UnmanagedOverrides.Elements(); len(u) != 1 {
		t.Fatalf("unmanaged = %v", u)
	}

	// A control-panel edit shows in Read, so the next plan changes it back.
	f.banks["example-helper"]["retain_mission"] = json.RawMessage(`"panel edit"`)
	rresp := resource.ReadResponse{State: cresp.State}
	r.Read(ctx, resource.ReadRequest{State: cresp.State}, &rresp)
	_ = rresp.State.Get(ctx, &got)
	var m map[string]string
	_ = got.Overrides.ElementsAs(ctx, &m, false)
	if m["retain_mission"] != `"panel edit"` {
		t.Fatalf("drift not read back: %v", m)
	}

	// Delete clears the managed keys and leaves retain_chunk_size alone.
	var dresp resource.DeleteResponse
	r.Delete(ctx, resource.DeleteRequest{State: rresp.State}, &dresp)
	if dresp.Diagnostics.HasError() {
		t.Fatal(dresp.Diagnostics)
	}
	if over := f.banks["example-helper"]; len(over) != 1 || string(over["retain_chunk_size"]) != "3000" {
		t.Fatalf("after delete: %v", over)
	}
}

func TestBankConfigRefusesMissingBank(t *testing.T) {
	f, c := newFake(t)
	ctx := context.Background()
	r := &bankConfigResource{client: c}
	plan := schemaOf(t, r)
	_ = plan.Set(ctx, bankConfigModel{ID: types.StringUnknown(), BankID: types.StringValue("nope"),
		Overrides: strMap(t, map[string]string{"retain_mission": `"x"`}), UnmanagedOverrides: types.MapUnknown(types.StringType)})
	resp := resource.CreateResponse{State: schemaOf(t, r)}
	r.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan{Schema: plan.Schema, Raw: plan.Raw}}, &resp)
	if !resp.Diagnostics.HasError() || len(f.patches) != 0 || len(f.banks) != 0 {
		t.Fatalf("a PATCH reached a missing bank: %v %v", resp.Diagnostics, f.patches)
	}
}

func TestImportTakesEveryOverrideAsManaged(t *testing.T) {
	f, c := newFake(t)
	ctx := context.Background()
	f.banks["example-helper"] = map[string]json.RawMessage{"reflect_mission": json.RawMessage(`"x"`)}
	r := &bankConfigResource{client: c}
	st := schemaOf(t, r)
	_ = st.Set(ctx, bankConfigModel{ID: types.StringValue("example-helper"), BankID: types.StringValue("example-helper"),
		Overrides: types.MapNull(types.StringType), UnmanagedOverrides: types.MapNull(types.StringType)})
	resp := resource.ReadResponse{State: st}
	r.Read(ctx, resource.ReadRequest{State: st}, &resp)
	var got bankConfigModel
	_ = resp.State.Get(ctx, &got)
	if len(got.Overrides.Elements()) != 1 || len(got.UnmanagedOverrides.Elements()) != 0 {
		t.Fatalf("import read: %v / %v", got.Overrides, got.UnmanagedOverrides)
	}
}
