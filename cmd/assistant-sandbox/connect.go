// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"context"
	"errors"
	"os"

	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/spf13/pflag"
)

type attachment struct {
	address *string
	id      *string
}

func attachFlags(flags *pflag.FlagSet) attachment {
	return attachment{
		address: flags.String("host", "", "URL of a running local Host API"),
		id:      flags.String("sandbox", "", "Existing sandbox ID on the Host"),
	}
}

func (a attachment) connect(ctx context.Context) (*sandbox.HostSandbox, error) {
	if *a.address == "" && *a.id == "" {
		return nil, nil
	}
	if *a.address == "" || *a.id == "" {
		return nil, errors.New("--host and --sandbox must be used together")
	}
	client, err := sandbox.ConnectHost(*a.address, os.Getenv("ASSISTANT_SANDBOX_HOST_TOKEN"))
	if err != nil {
		return nil, err
	}
	guest, err := client.Attach(ctx, *a.id)
	return &guest, err
}

func networkFlags(flags *pflag.FlagSet) (*[]string, *[]string) {
	egress := flags.StringArray("allow-egress", nil, "Allow HTTPS proxy connections to HOST[:PORT] (repeatable)")
	publish := flags.StringArray("publish", nil, "Forward loopback HOST_PORT to GUEST_PORT as HOST_PORT:GUEST_PORT (repeatable)")
	return egress, publish
}
