resource "litmus-chaos_project" "payments" {
  name = "Payments"
}

resource "litmus-chaos_probe" "health" {
  project_id = litmus-chaos_project.payments.id
  name       = "payments-health"
  timeout    = "5s"
  interval   = "2s"
  attempts   = 3

  http = {
    url           = "http://payments.default.svc/health"
    method        = "GET"
    criteria      = "=="
    response_code = "200"
  }
}

resource "litmus-chaos_probe" "errors" {
  project_id = litmus-chaos_project.payments.id
  name       = "payments-errors"
  timeout    = "10s"
  interval   = "5s"

  prometheus = {
    endpoint   = "http://prometheus.monitoring.svc:9090"
    query      = "sum(rate(http_requests_total{code=~\"5..\"}[1m]))"
    comparator = { type = "float", criteria = "<=", value = "0.1" }
  }
}
