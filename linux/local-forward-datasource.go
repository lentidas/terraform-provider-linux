package linux

import (
	"context"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

const (
	attrLocalForwardProviderOverride = "provider_override"
	attrLocalForwardRHost            = "remote_host"
	attrLocalForwardRPort            = "remote_port"
	attrLocalForwardLHost            = "local_host"
	attrLocalForwardLPort            = "local_port"
	attrLocalForwardHost             = "host"
	attrLocalForwardPort             = "port"
)

var schemaLocalForwardDataSource = map[string]*schema.Schema{
	attrLocalForwardProviderOverride: {
		Description: descProviderOverride,
		Type:        schema.TypeList,
		Optional:    true,
		MaxItems:    1,
		Elem: &schema.Resource{
			Schema: subSchemaProviderOverride,
		},
	},

	attrLocalForwardRHost: {
		Description: "Host that the SSH server forwards connections to, resolved from the SSH server.",
		Type:        schema.TypeString,
		Required:    true,
	},
	attrLocalForwardRPort: {
		Description: "Port that the SSH server forwards connections to.",
		Type:        schema.TypeInt,
		Required:    true,
	},

	attrLocalForwardLHost: {
		Description: "Local address to listen on. The default, `127.0.0.1`, only accepts connections from this machine. " +
			"Use `0.0.0.0` to accept connections on every network interface, which lets other machines use the " +
			"credentials of the SSH connection through the forward.",
		Type:     schema.TypeString,
		Optional: true,
		Default:  "127.0.0.1",
	},
	attrLocalForwardLPort: {
		Type:        schema.TypeInt,
		Optional:    true,
		Description: "Local port to listen on. The default, `0`, picks a random free port.",
		Default:     0,
	},

	attrLocalForwardHost: {
		Type:        schema.TypeString,
		Description: "Local address that is listening for connections. It equals `local_host`.",
		Computed:    true,
	},
	attrLocalForwardPort: {
		Type:        schema.TypeInt,
		Description: "Local port that is listening for connections. It equals `local_port`, or the port that was picked when `local_port` is `0`.",
		Computed:    true,
	},
}

type handlerLocalForwardDataSource struct {
}

func (h handlerLocalForwardDataSource) Read(ctx context.Context, rd *schema.ResourceData, meta interface{}) (d diag.Diagnostics) {
	l, err := getLinux(meta.(*linuxPool), rd)
	if err != nil {
		return diag.FromErr(err)
	}

	host := rd.Get(attrLocalForwardLHost).(string)
	port, err := l.lforwardTCP(ctx, forwardKey{
		localHost:  host,
		localPort:  rd.Get(attrLocalForwardLPort).(int),
		remoteHost: rd.Get(attrLocalForwardRHost).(string),
		remotePort: rd.Get(attrLocalForwardRPort).(int),
	})
	if err != nil {
		return diag.FromErr(err)
	}

	if err := rd.Set(attrLocalForwardHost, host); err != nil {
		return diag.FromErr(err)
	}
	if err := rd.Set(attrLocalForwardPort, port); err != nil {
		return diag.FromErr(err)
	}
	rd.SetId("static")
	return
}

func localforwardDataSource() *schema.Resource {
	h := handlerLocalForwardDataSource{}
	return &schema.Resource{
		Description: "Establishes SSH local port forwarding through the connection of the provider. The forward belongs " +
			"to the provider process: reading again with the same arguments reuses it, and it ends when OpenTofu or " +
			"Terraform stops the provider, which happens once the last object that uses the provider is done. " +
			"Make sure the data source is read during apply, for example with `depends_on` on a resource of the same " +
			"provider, and run whatever uses the forward from a resource of that provider. A resource of another " +
			"provider, such as `null_resource`, may run after the forward is gone. If the SSH connection is lost, the " +
			"forward closes and the next read opens a new one.",
		Schema:      schemaLocalForwardDataSource,
		ReadContext: h.Read,
	}
}
