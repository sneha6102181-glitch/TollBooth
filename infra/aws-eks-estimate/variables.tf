# Sized from what the kind cluster requests (docs/requirements.md), one size up where a
# laptop would be too tight for production. A pull request that changes these values
# gets the cost difference as a comment, checked against policies/infracost.rego.

variable "region" {
  type    = string
  default = "us-east-1"
}

variable "system_nodes" {
  description = "Platform pods: monitoring, Argo CD, KEDA, Sealed Secrets, gateway (~5 GiB requested locally)."
  type = object({
    instance_type = string
    count         = number
  })
  default = { instance_type = "m7i.large", count = 2 } # 2 vCPU, 8 GiB each
}

variable "chat_nodes" {
  description = "Chat pool (0.5B model): one llama.cpp replica per node, scaled 1-3 by KEDA."
  type = object({
    instance_type = string
    min           = number
    max           = number
    desired       = number
  })
  default = { instance_type = "c7i.4xlarge", min = 1, max = 3, desired = 1 } # 4 vCPU, 8 GiB
}

variable "batch_nodes" {
  description = "Batch pool (1.5B model): scales to zero when idle."
  type = object({
    instance_type = string
    max           = number
  })
  default = { instance_type = "c7i.2xlarge", max = 1 } # 8 vCPU, 16 GiB
}

variable "postgres_instance_class" {
  description = "Teams, keys, usage ledger: small and write-light."
  type        = string
  default     = "db.t4g.small"
}

variable "cache_node_type" {
  description = "Rate limits, budgets, response cache."
  type        = string
  default     = "cache.t4g.small"
}

variable "observability_volume_gb" {
  description = "gp3 volume for each of Prometheus and Loki."
  type        = number
  default     = 50
}
