// Command terraform-provider-hindsight serves the Hindsight provider to
// OpenTofu.
package main

import (
	"context"
	"flag"
	"log"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"

	"github.com/TheseusInstitute/tf-hindsight/internal/provider"
)

var version = "dev"

func main() {
	var debug bool
	flag.BoolVar(&debug, "debug", false, "run with support for debuggers")
	flag.Parse()
	err := providerserver.Serve(context.Background(), provider.New(version), providerserver.ServeOpts{
		Address: "registry.opentofu.org/theseus/hindsight",
		Debug:   debug,
	})
	if err != nil {
		log.Fatal(err)
	}
}
