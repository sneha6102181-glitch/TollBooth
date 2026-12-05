variable "cluster_name" {
  type    = string
  default = "tollbooth"
}

variable "node_image" {
  description = "kindest/node image. null = kind's default for the installed provider version."
  type        = string
  default     = null
}

variable "models_dir" {
  description = "Host directory holding GGUF models; mounted read-only into the node at /models."
  type        = string
  default     = null
}
