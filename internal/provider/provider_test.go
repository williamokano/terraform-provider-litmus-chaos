package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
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

	host := os.Getenv("LITMUS_TEST_HOST")
	credentials := litmus.Credentials{
		Username: os.Getenv("LITMUS_TEST_USERNAME"),
		Password: os.Getenv("LITMUS_TEST_PASSWORD"),
	}
	if host == "" {
		host = "http://localhost:" + cmp.Or(os.Getenv("LITMUS_PORT"), "1337")
		credentials = litmus.Credentials{Username: "admin", Password: "Litmus@123"}
		changeInitialPassword(t, host, credentials)
	}
	t.Logf("testing against %s", host)
	t.Setenv("LITMUS_CHAOS_HOST", host)
	t.Setenv("LITMUS_CHAOS_TOKEN", "")
	t.Setenv("LITMUS_CHAOS_GRAPHQL_PATH", "")
	t.Setenv("LITMUS_CHAOS_USERNAME", credentials.Username)
	t.Setenv("LITMUS_CHAOS_PASSWORD", credentials.Password)

	client, err := litmus.New(t.Context(), host, credentials)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// testAccUserClient does the same as testAccClient for a new user who is not an admin.
func testAccUserClient(t *testing.T, admin *litmus.Client) *litmus.Client {
	t.Helper()
	initial := litmus.Credentials{Username: "tfacc" + acctest.RandString(8), Password: "Aa1@" + acctest.RandString(12)}
	_, err := admin.CreateUser(t.Context(), litmus.CreateUserRequest{
		Username: initial.Username, Password: initial.Password, Role: litmus.RoleUser, Name: "Test User",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // Litmus cannot delete users
		if err := admin.DeactivateUser(context.WithoutCancel(t.Context()), initial.Username); err != nil {
			t.Error(err)
		}
	})

	host := os.Getenv("LITMUS_CHAOS_HOST")
	client, err := litmus.New(t.Context(), host, initial)
	if err != nil {
		t.Fatal(err)
	}
	password := "Aa1@" + acctest.RandString(12)
	if err := client.UpdatePassword(t.Context(), initial.Password, password); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LITMUS_CHAOS_USERNAME", initial.Username)
	t.Setenv("LITMUS_CHAOS_PASSWORD", password)
	client, err = litmus.New(t.Context(), host, litmus.Credentials{Username: initial.Username, Password: password})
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
	if apiErr, ok := errors.AsType[*litmus.APIError](err); ok && apiErr.Code == "invalid_credentials" {
		return // already changed
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := client.UpdatePassword(t.Context(), initialPassword, credentials.Password); err != nil {
		t.Fatal(err)
	}
}

// fakeLitmus serves fixed answers, by GraphQL operation or by path, and fails the test on
// any other request. With the key "agent", questions to agents get that
// answer, or none if it is empty.
func fakeLitmus(t *testing.T, answers map[string]answer, options ...litmus.Option) *litmus.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		if r.Header.Get("Upgrade") == "websocket" {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = conn.Close() }()
			message := `{"type":"data","id":"1","payload":{"data":` + answers["agent"].body + `}}`
			frame := []byte{0x81, 126, byte(len(message) >> 8), byte(len(message))} // text with a length of 16 bits
			_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"))
			if answers["agent"].body != "" {
				_, _ = conn.Write(append(frame, message...))
			}
			_, _ = io.Copy(io.Discard, conn) // until the client closes it
			return
		}
		if key == "/api/query" {
			var body struct{ Query string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if match := regexp.MustCompile(`(\w+)\(projectID: `).FindStringSubmatch(body.Query); match != nil {
				key = match[1]
			}
		}
		answer, ok := answers[key]
		if !ok {
			t.Errorf("unexpected request: %s", key)
		}
		w.WriteHeader(cmp.Or(answer.status, http.StatusOK))
		_, _ = w.Write([]byte(answer.body))
	}))
	t.Cleanup(server.Close)
	client, err := litmus.New(t.Context(), server.URL, litmus.Credentials{Token: "token"}, options...)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

type answer struct {
	status int
	body   string
}

func TestConfigure(t *testing.T) {
	var gotAuth, gotLogin string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/login" {
			body, _ := io.ReadAll(r.Body)
			gotLogin = string(body)
			_, _ = w.Write([]byte(`{"accessToken":"session"}`))
			return
		}
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	tests := map[string]struct {
		config, env map[string]string
		wantAuth    string
		wantLogin   string
		wantErrors  int
	}{
		"token in the configuration": {
			config: map[string]string{"host": server.URL, "token": "mine"}, wantAuth: "Bearer mine",
		},
		"everything in the environment": {
			env: map[string]string{"HOST": server.URL, "TOKEN": "env"}, wantAuth: "Bearer env",
		},
		"configuration wins": {
			config:   map[string]string{"host": server.URL, "token": "mine"},
			env:      map[string]string{"HOST": "http://127.0.0.1:1", "TOKEN": "env"},
			wantAuth: "Bearer mine",
		},
		"token wins over the password": {
			config:   map[string]string{"host": server.URL, "username": "u", "password": "p"},
			env:      map[string]string{"TOKEN": "env"},
			wantAuth: "Bearer env",
		},
		"empty token ignores the environment": {
			config:   map[string]string{"host": server.URL, "token": "", "username": "u", "password": "p"},
			env:      map[string]string{"TOKEN": "env"},
			wantAuth: "Bearer session", wantLogin: `{"password":"p","username":"u"}`,
		},
		"nothing":     {wantErrors: 2},
		"no host":     {config: map[string]string{"token": "mine"}, wantErrors: 1},
		"no password": {config: map[string]string{"host": server.URL, "username": "u"}, wantErrors: 1},
		"no username": {config: map[string]string{"host": server.URL, "password": "p"}, wantErrors: 1},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			gotAuth, gotLogin = "", ""
			for _, key := range []string{"HOST", "TOKEN", "USERNAME", "PASSWORD"} {
				t.Setenv("LITMUS_CHAOS_"+key, test.env[key])
			}
			resp := configure(t, test.config)
			if got := resp.Diagnostics.ErrorsCount(); got != test.wantErrors {
				t.Fatalf("errors = %v", resp.Diagnostics)
			}
			if test.wantErrors > 0 {
				return
			}
			client, ok := resp.ResourceData.(*litmus.Client)
			if !ok {
				t.Fatalf("resource data = %T", resp.ResourceData)
			}
			if _, err := client.ListUsers(t.Context()); err != nil {
				t.Fatal(err)
			}
			if gotAuth != test.wantAuth || gotLogin != test.wantLogin {
				t.Errorf("authorization = %q, login = %q", gotAuth, gotLogin)
			}
		})
	}
}

func TestGraphQLPath(t *testing.T) {
	for path, want := range map[string]string{"": "/api/query", "custom/query": "/custom/query"} {
		var got string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.URL.Path
			_, _ = w.Write([]byte(`{"data":{"getServerVersion":{"value":"3.33.0"}}}`))
		}))
		t.Setenv("LITMUS_CHAOS_HOST", server.URL)
		t.Setenv("LITMUS_CHAOS_TOKEN", "token")
		t.Setenv("LITMUS_CHAOS_GRAPHQL_PATH", path)
		client, ok := configure(t, nil).ResourceData.(*litmus.Client)
		if !ok {
			t.Fatal("the provider was not configured")
		}
		if _, err := client.ServerVersion(t.Context()); err != nil {
			t.Fatal(err)
		}
		server.Close()
		if got != want {
			t.Errorf("LITMUS_CHAOS_GRAPHQL_PATH=%q called %s", path, got)
		}
	}
}

// configure runs Configure with these arguments and leaves the others out.
func configure(t *testing.T, arguments map[string]string) provider.ConfigureResponse {
	t.Helper()
	p := New("test")()
	var schema provider.SchemaResponse
	p.Schema(t.Context(), provider.SchemaRequest{}, &schema)
	values := map[string]tftypes.Value{}
	for key := range schema.Schema.Attributes {
		values[key] = tftypes.NewValue(tftypes.String, nil)
		if value, ok := arguments[key]; ok {
			values[key] = tftypes.NewValue(tftypes.String, value)
		}
	}
	var resp provider.ConfigureResponse
	p.Configure(t.Context(), provider.ConfigureRequest{Config: tfsdk.Config{
		Schema: schema.Schema,
		Raw:    tftypes.NewValue(schema.Schema.Type().TerraformType(t.Context()), values),
	}}, &resp)
	return resp
}
