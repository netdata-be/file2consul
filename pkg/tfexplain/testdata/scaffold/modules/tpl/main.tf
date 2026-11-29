variable "global" {
  type    = object({ env = string })
  default = { env = "uat" }
}

variable "settings" {
  type = object({
    upload_to_s3 = number
    source       = optional(string)
    auth = object({
      allowed_issuers = optional(string)
      static_issuer   = optional(string)
    })
  })
  validation {
    condition     = contains([0, 1], var.settings.upload_to_s3)
    error_message = "upload_to_s3 must be 0 or 1."
  }
}

locals {
  settings = merge(var.global, var.settings)
}

output "jobspec" {
  value = templatefile("${path.module}/job.tpl", { var = local.settings })
}
