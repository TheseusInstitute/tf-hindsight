package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/TheseusInstitute/tf-hindsight/internal/client"
)

// hindsight_bank: a bank's existence. Its settings live in
// hindsight_bank_config, so the two never write the same key.
type bankResource struct {
	client *client.Client
}

type bankModel struct {
	ID                         types.String `tfsdk:"id"`
	BankID                     types.String `tfsdk:"bank_id"`
	EnableObservationsOnCreate types.Bool   `tfsdk:"enable_observations_on_create"`
	AllowDestroy               types.Bool   `tfsdk:"allow_destroy"`
}

func newBankResource() resource.Resource { return &bankResource{} }

func (r *bankResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_bank"
}

func (r *bankResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A Hindsight memory bank. Destroying one deletes every memory in it, so destroy is refused unless allow_destroy is true in state.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Same as bank_id.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"bank_id": schema.StringAttribute{
				Required:      true,
				Description:   "The bank id. Changing it means a new bank, which needs allow_destroy on the old one.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"enable_observations_on_create": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Sent as enable_observations in the creating PUT only. Later changes are stored and sent nowhere; manage the key with hindsight_bank_config.",
			},
			"allow_destroy": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(false),
				Description: "Must be true, applied to state before the destroy, for a destroy or replacement to delete the bank. False refuses with an error.",
			},
		},
	}
}

func (r *bankResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *bankResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan bankModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	bank := plan.BankID.ValueString()
	// PUT creates or updates. A bank that already exists belongs to whoever
	// made it, so creating over it is refused and import is the way in.
	if _, err := r.client.GetConfig(ctx, bank); err == nil {
		resp.Diagnostics.AddError("Bank already exists",
			fmt.Sprintf("Bank %q exists in Hindsight. Import it with `tofu import` instead of creating it.", bank))
		return
	} else if !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Reading bank before create failed", err.Error())
		return
	}
	body := map[string]any{"enable_observations": plan.EnableObservationsOnCreate.ValueBool()}
	if err := r.client.CreateBank(ctx, bank, body); err != nil {
		resp.Diagnostics.AddError("Creating bank failed", err.Error())
		return
	}
	plan.ID = plan.BankID
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *bankResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state bankModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	_, err := r.client.GetConfig(ctx, state.BankID.ValueString())
	if errors.Is(err, client.ErrNotFound) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Reading bank failed", err.Error())
		return
	}
	state.ID = state.BankID
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *bankResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// Only allow_destroy and enable_observations_on_create can change in
	// place, and neither is sent anywhere.
	var plan bankModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ID = plan.BankID
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *bankResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state bankModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := destroyAllowed(state.BankID.ValueString(), state.AllowDestroy); err != nil {
		resp.Diagnostics.AddError("Bank destroy refused", err.Error())
		return
	}
	err := r.client.DeleteBank(ctx, state.BankID.ValueString())
	if err != nil && !errors.Is(err, client.ErrNotFound) {
		resp.Diagnostics.AddError("Deleting bank failed", err.Error())
	}
}

// destroyAllowed is the guard: only an explicit true lets a destroy
// through, and null, unknown or false refuse (invariant
// no-permissive-fallback).
func destroyAllowed(bank string, allow types.Bool) error {
	if allow.IsNull() || allow.IsUnknown() || !allow.ValueBool() {
		return fmt.Errorf("destroying bank %q would delete every memory in it. Set allow_destroy = true and apply that first, or remove the resource from state with `tofu state rm` to leave the bank in place", bank)
	}
	return nil
}

func (r *bankResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("bank_id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("allow_destroy"), false)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("enable_observations_on_create"), true)...)
}
