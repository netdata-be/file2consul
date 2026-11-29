variable "domain" {
  type = string
}

variable "svc" {
  type = object({
    host = string
    port = optional(number, 80)
  })
}

output "host" {
  value = "${var.svc.host}.${var.domain}"
}
