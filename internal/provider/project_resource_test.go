package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	litmus "github.com/williamokano/litmus-chaos-thin-client"
)

const projectAddress = "litmus-chaos_project.test"

func projectConfig(name string) string {
	return fmt.Sprintf("resource \"litmus-chaos_project\" \"test\" {\n  name = %q\n}\n", name)
}

func TestAccProjectResource(t *testing.T) {
	client := testAccClient(t)
	name := acctest.RandomWithPrefix("tf-acc")
	var id string

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(*terraform.State) error {
			list, err := client.ListProjects(t.Context(), litmus.ListProjectsRequest{Name: name})
			if err != nil {
				return err
			}
			if list.Total != 0 {
				return fmt.Errorf("%d projects left in Litmus", list.Total)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: projectConfig(name),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(projectAddress, "name", name),
					resource.TestCheckResourceAttrSet(projectAddress, "last_updated"),
					resource.TestCheckResourceAttrWith(projectAddress, "id", func(value string) error {
						id = value
						_, err := client.GetProject(t.Context(), value)
						return err
					}),
				),
			},
			{
				ResourceName:            projectAddress,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"last_updated"},
			},
			{
				ResourceName:  projectAddress,
				ImportState:   true,
				ImportStateId: "no-such-project",
				ExpectError:   regexp.MustCompile("no-such-project"),
			},
			{
				// Renames in place.
				Config: projectConfig(name + "-renamed"),
				Check: resource.TestCheckResourceAttrWith(projectAddress, "id", func(value string) error {
					if value != id {
						return fmt.Errorf("the project was replaced: %s became %s", id, value)
					}
					project, err := client.GetProject(t.Context(), value)
					if err == nil && project.Name != name+"-renamed" {
						return fmt.Errorf("name in Litmus = %q", project.Name)
					}
					return err
				}),
			},
			{
				// Creates it again when someone else deleted it.
				PreConfig: func() {
					if err := client.DeleteProject(t.Context(), id); err != nil {
						t.Fatal(err)
					}
				},
				Config: projectConfig(name + "-renamed"),
				Check: resource.TestCheckResourceAttrWith(projectAddress, "id", func(value string) error {
					if value == id {
						return fmt.Errorf("the project was not created again")
					}
					return nil
				}),
			},
		},
	})
}

func TestProjectExists(t *testing.T) {
	page := func(total int, ids ...string) string {
		for i, id := range ids {
			ids[i] = fmt.Sprintf(`{"projectID":%q}`, id)
		}
		return fmt.Sprintf(`{"data":{"projects":[%s],"totalNumberOfProjects":%d}}`, strings.Join(ids, ","), total)
	}
	tests := map[string]struct {
		status  int
		pages   []string
		want    bool
		wantErr bool
	}{
		"found":             {200, []string{page(2, "other", "wanted")}, true, false},
		"found later":       {200, []string{page(51, "other"), page(51, "wanted")}, true, false},
		"missing":           {200, []string{page(1, "other")}, false, false},
		"missing in all":    {200, []string{page(51, "other"), page(51, "another")}, false, false},
		"no projects":       {200, []string{`{"message":"No projects found"}`}, false, true},
		"fails half way":    {200, []string{page(51, "other"), `{"message":"No projects found"}`}, false, true},
		"error from Litmus": {500, []string{`{"error":"server_error"}`}, false, true},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.URL.Query().Get("page"); got != fmt.Sprint(calls) || calls >= len(test.pages) {
					t.Errorf("unexpected request for page %s", got)
					w.WriteHeader(http.StatusTeapot)
					return
				}
				w.WriteHeader(test.status)
				_, _ = fmt.Fprint(w, test.pages[calls])
				calls++
			}))
			defer server.Close()

			client, err := litmus.New(t.Context(), server.URL, litmus.Credentials{Token: "token"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := (&projectResource{client: client}).projectExists(t.Context(), "wanted")
			if got != test.want || (err != nil) != test.wantErr {
				t.Errorf("got %v, %v", got, err)
			}
		})
	}
}
