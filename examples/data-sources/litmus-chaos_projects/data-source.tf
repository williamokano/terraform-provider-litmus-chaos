data "litmus-chaos_projects" "platform" {
  name_regex    = "^platform-"
  tags          = ["team-platform"]
  created_by_me = true
}

output "platform_project_ids" {
  value = { for project in data.litmus-chaos_projects.platform.projects : project.name => project.id }
}
