variable "svc" {
  description = "Settings of the service"
  default     = { job_enabled = false }
}

variable "vault" {
  sensitive = true
  type = object({
    address = optional(string, "vault.example.org")
    token   = string
  })
}

module "svc" {
  count    = var.svc.job_enabled ? 1 : 0
  source   = "./modules/outer"
  settings = var.svc
}

variable "tpl" {
  default = { job_enabled = false }
}

module "tpl" {
  count    = var.tpl.job_enabled ? 1 : 0
  source   = "./modules/tpl"
  settings = var.tpl
}
