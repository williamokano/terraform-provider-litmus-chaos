# Create a new project
resource "litmus-chaos_project" "main_project" {
  name = "Main Project"

  # Optional. Litmus cannot change these later.
  description = "Where everything starts"
  tags        = ["team-platform"]
}
