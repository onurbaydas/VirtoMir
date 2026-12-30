package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/onurbaydas/virtomir/integrations/terraform-provider-virtomir/internal/client"
)

// platformMachinesData lists the machines of the servers added to VirtoMir (Proxmox VE, VMware,
// Hyper-V, …).
type platformMachinesData struct{ c *client.Client }

func newPlatformMachinesData() datasource.DataSource { return &platformMachinesData{} }

type platformMachinesModel struct {
	Platform types.String           `tfsdk:"platform"`
	Name     types.String           `tfsdk:"name"`
	Machines []platformMachineModel `tfsdk:"machines"`
}

type platformMachineModel struct {
	Platform  types.String `tfsdk:"platform"`
	ID        types.String `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	State     types.String `tfsdk:"state"`
	VCPUs     types.Int64  `tfsdk:"vcpus"`
	MemoryMB  types.Int64  `tfsdk:"memory_mb"`
	Host      types.String `tfsdk:"host"`
	Addresses types.List   `tfsdk:"addresses"`
}

func (d *platformMachinesData) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_platform_machines"
}

func (d *platformMachinesData) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = dschema.Schema{
		Description: "The machines of the servers and other hypervisors added to VirtoMir.",
		Attributes: map[string]dschema.Attribute{
			"platform": dschema.StringAttribute{Optional: true, Description: "Only those of this server, e.g. proxmox@pve-01."},
			"name":     dschema.StringAttribute{Optional: true, Description: "Only those with this name."},
			"machines": dschema.ListNestedAttribute{Computed: true, NestedObject: dschema.NestedAttributeObject{Attributes: map[string]dschema.Attribute{
				"platform":  dschema.StringAttribute{Computed: true},
				"id":        dschema.StringAttribute{Computed: true, Description: "Its ID on the platform."},
				"name":      dschema.StringAttribute{Computed: true},
				"state":     dschema.StringAttribute{Computed: true, Description: "unknown while its server does not answer."},
				"vcpus":     dschema.Int64Attribute{Computed: true},
				"memory_mb": dschema.Int64Attribute{Computed: true},
				"host":      dschema.StringAttribute{Computed: true, Description: "The host of the platform it is on."},
				"addresses": dschema.ListAttribute{Computed: true, ElementType: types.StringType},
			}}},
		},
	}
}

func (d *platformMachinesData) Configure(_ context.Context, req datasource.ConfigureRequest, _ *datasource.ConfigureResponse) {
	d.c = clientFrom(req.ProviderData)
}

func readPlatformMachines(ctx context.Context, c *client.Client, platform, name string) ([]platformMachineModel, error) {
	all, err := c.PlatformMachines(ctx)
	if err != nil {
		return nil, err
	}
	out := []platformMachineModel{}
	for _, m := range all {
		if platform != "" && m.Platform != platform || name != "" && m.Name != name {
			continue
		}
		addrs, _ := types.ListValueFrom(ctx, types.StringType, nonNil(m.Addresses))
		out = append(out, platformMachineModel{Platform: types.StringValue(m.Platform), ID: types.StringValue(m.ID), Name: types.StringValue(m.Name),
			State: types.StringValue(m.State), VCPUs: types.Int64Value(m.VCPUs), MemoryMB: types.Int64Value(m.MemoryMiB), Host: types.StringValue(m.Node), Addresses: addrs})
	}
	return out, nil
}

func (d *platformMachinesData) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var in platformMachinesModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &in)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var err error
	if in.Machines, err = readPlatformMachines(ctx, d.c, in.Platform.ValueString(), in.Name.ValueString()); err != nil {
		resp.Diagnostics.AddError("Machines not read", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &in)...)
}
