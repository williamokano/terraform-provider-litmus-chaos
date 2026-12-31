resource "litmus-chaos_probe" "web_pods" {
  project_id = litmus-chaos_project.payments.id
  name       = "web-pods"
  timeout    = "10s"
  interval   = "2s"
  attempts   = 5
  kubernetes = {
    version        = "v1"
    resource       = "pods"
    namespace      = "payments"
    label_selector = "app=web"
    operation      = "present"
  }
}

# Deletes a pod of the deployment "web", and checks that there are pods afterwards. The
# agent has to be connected, but Terraform waits a few minutes for it.
resource "litmus-chaos_experiment" "pod_delete" {
  project_id        = litmus-chaos_project.payments.id
  infrastructure_id = litmus-chaos_infrastructure.staging.id
  description       = "Payments survives losing a pod"
  tags              = ["payments"]

  manifest = <<-EOT
    apiVersion: argoproj.io/v1alpha1
    kind: Workflow
    metadata:
      name: pod-delete
      namespace: ${litmus-chaos_infrastructure.staging.namespace}
    spec:
      entrypoint: main
      serviceAccountName: argo-chaos
      securityContext:
        runAsUser: 1000
        runAsNonRoot: true
      arguments:
        parameters:
          - name: namespace
            value: ${litmus-chaos_infrastructure.staging.namespace}
      templates:
        - name: main
          steps:
            - - name: install-fault
                template: install-fault
            - - name: pod-delete
                template: pod-delete

        - name: install-fault
          inputs:
            artifacts:
              - name: pod-delete
                path: /tmp/pod-delete.yaml
                raw:
                  data: |
                    apiVersion: litmuschaos.io/v1alpha1
                    kind: ChaosExperiment
                    metadata:
                      name: pod-delete
                    spec:
                      definition:
                        scope: Namespaced
                        image: litmuschaos/go-runner:3.33.0
                        command: ["/bin/bash"]
                        args: ["-c", "./experiments -name pod-delete"]
                        env:
                          - name: TOTAL_CHAOS_DURATION
                            value: "15"
                        labels: # the fault never starts without any
                          name: pod-delete
          container:
            image: litmuschaos/k8s:latest
            command: [sh, -c]
            args: ["kubectl apply -f /tmp/pod-delete.yaml -n {{workflow.parameters.namespace}}"]

        - name: pod-delete
          metadata:
            labels:
              weight: "10"
          inputs:
            artifacts:
              - name: pod-delete
                path: /tmp/engine.yaml
                raw:
                  data: |
                    apiVersion: litmuschaos.io/v1alpha1
                    kind: ChaosEngine
                    metadata:
                      generateName: pod-delete
                      namespace: '{{workflow.parameters.namespace}}'
                      annotations:
                        probeRef: '[{"name":"${litmus-chaos_probe.web_pods.name}","mode":"EOT"}]'
                    spec:
                      engineState: active
                      chaosServiceAccount: litmus-admin
                      appinfo:
                        appns: payments
                        applabel: app=web
                        appkind: deployment
                      experiments:
                        - name: pod-delete
                          spec:
                            components:
                              env:
                                - name: TOTAL_CHAOS_DURATION
                                  value: "15"
                                - name: CHAOS_INTERVAL
                                  value: "5"
          container:
            image: litmuschaos/litmus-checker:latest
            args: ["-file=/tmp/engine.yaml", "-saveName=/tmp/engine-name"]
  EOT
}

# A CronWorkflow runs on its schedule while this is enabled. Its template uses the names
# of the probe and the namespace, as above.
resource "litmus-chaos_experiment" "nightly" {
  project_id        = litmus-chaos_project.payments.id
  infrastructure_id = litmus-chaos_infrastructure.staging.id
  schedule_enabled  = true
  manifest = templatefile("nightly.yaml", {
    namespace = litmus-chaos_infrastructure.staging.namespace
    probe     = litmus-chaos_probe.web_pods.name
  })
}
