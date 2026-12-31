# Users are imported by their username. The next apply activates the ones who are deactivated,
# with password_wo. The others keep their password, unless password_wo_version is set.
terraform import litmus-chaos_user.jane "jane.doe"
