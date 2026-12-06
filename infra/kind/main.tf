# Local Kubernetes for Tollbooth.
#
# Single node on purpose: on a 16 GB laptop every extra kind node costs ~500 MB
# of kubelet/containerd overhead and buys nothing (all nodes share the same CPU).
# Replica scaling is still real: each llama.cpp pod gets its own CPU limit.

locals {
  models_dir = coalesce(var.models_dir, abspath("${path.module}/../../.cache/models"))

  # host port -> NodePort. Fixed so docs/demos can use stable localhost URLs.
  port_map = {
    gateway    = { host = 8080, node = 30080 }
    grafana    = { host = 3000, node = 30300 }
    prometheus = { host = 9090, node = 30900 }
    agent_ui   = { host = 8090, node = 30090 }
    argocd     = { host = 8443, node = 30443 }
  }
}

resource "kind_cluster" "this" {
  name           = var.cluster_name
  node_image     = var.node_image
  wait_for_ready = true

  kind_config {
    kind        = "Cluster"
    api_version = "kind.x-k8s.io/v1alpha4"

    node {
      role = "control-plane"

      kubeadm_config_patches = [<<-YAML
        kind: InitConfiguration
        nodeRegistration:
          kubeletExtraArgs:
            node-labels: "tollbooth.dev/pool=general"
            # keep headroom so a runaway model pod OOMs instead of the node
            system-reserved: "memory=512Mi"
      YAML
      ]

      # Host model cache, read once by `make models-node`, which copies the weights to
      # /models on the node's own disk. Reading through this Docker Desktop (9p) share
      # took 4-25 s per 1.5B model load, depending on Windows' file cache (ADR-0003).
      extra_mounts {
        host_path      = local.models_dir
        container_path = "/models-src"
        read_only      = true
      }

      dynamic "extra_port_mappings" {
        for_each = local.port_map
        content {
          container_port = extra_port_mappings.value.node
          host_port      = extra_port_mappings.value.host
          listen_address = "127.0.0.1"
        }
      }
    }
  }
}
