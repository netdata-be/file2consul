variable "_consul_path" {}

variable "env" {
  type = string
}

variable "consul_base_path" {
  type    = string
  default = "default/base"
}

variable "region" {
  type = string
}

variable "secret" {
  type      = string
  sensitive = true
}

variable "vault" {
  type = object({
    address = optional(string, "vault.example.org")
    token   = string
  })
}

variable "nomad" {
  type = object({
    address    = optional(string, "nomad.example.org")
    port       = optional(number, 4646)
    datacenter = list(string)
    region     = string
  })
}

variable "limits" {
  type = object({
    cpu = number
  })
}

variable "required_missing" {
  type = string
}

variable "tags" {
  type    = map(string)
  default = {}
}

variable "app" {
  default = { job_enabled = false }
}

variable "feature" {
  default = { enabled = false }
}
