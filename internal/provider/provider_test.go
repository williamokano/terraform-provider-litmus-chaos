package provider

import (
	"cmp"
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

// testAccProtoV6ProviderFactories are used to instantiate a provider during
// acceptance testing. The factory function will be invoked for every Terraform
// CLI command executed to create a provider server to which the CLI can
// reattach.
var testAccProtoV6ProviderFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"litmus-chaos": providerserver.NewProtocol6WithError(New("test")()),
}

// testAccClient returns a client for the Litmus of the acceptance tests, the one in
// dev/compose.yaml by default, and configures the provider to use it too. It skips
// the test when acceptance tests are off.
func testAccClient(t *testing.T) *litmus.Client {
	t.Helper()
	if os.Getenv(resource.EnvTfAcc) == "" {
		t.Skipf("acceptance tests need %s=1", resource.EnvTfAcc)
	}

	host := os.Getenv("LITMUS_CHAOS_HOST")
	credentials := litmus.Credentials{
		Token:    os.Getenv("LITMUS_CHAOS_TOKEN"),
		Username: os.Getenv("LITMUS_CHAOS_USERNAME"),
		Password: os.Getenv("LITMUS_CHAOS_PASSWORD"),
	}
	if host == "" {
		host = "http://localhost:" + cmp.Or(os.Getenv("LITMUS_PORT"), "1337")
		credentials = litmus.Credentials{Username: "admin", Password: "Litmus@123"}
		changeInitialPassword(t, host, credentials)
	}
	t.Setenv("LITMUS_CHAOS_HOST", host)
	t.Setenv("LITMUS_CHAOS_TOKEN", credentials.Token)
	t.Setenv("LITMUS_CHAOS_USERNAME", credentials.Username)
	t.Setenv("LITMUS_CHAOS_PASSWORD", credentials.Password)

	client, err := litmus.New(t.Context(), host, credentials)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// changeInitialPassword prepares a new local Litmus, which refuses to create
// projects until the default password changes.
func changeInitialPassword(t *testing.T, host string, credentials litmus.Credentials) {
	t.Helper()
	const initialPassword = "litmus"
	client, err := litmus.New(t.Context(), host, litmus.Credentials{Username: credentials.Username, Password: initialPassword})
	if err != nil {
		return // already changed
	}
	if err := client.UpdatePassword(t.Context(), initialPassword, credentials.Password); err != nil {
		t.Fatal(err)
	}
}
