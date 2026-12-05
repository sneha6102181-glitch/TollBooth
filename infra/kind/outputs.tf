output "kubeconfig_context" {
  value = "kind-${kind_cluster.this.name}"
}

output "endpoint" {
  value = kind_cluster.this.endpoint
}

output "ports" {
  value = { for k, v in local.port_map : k => "http://127.0.0.1:${v.host}" }
}
