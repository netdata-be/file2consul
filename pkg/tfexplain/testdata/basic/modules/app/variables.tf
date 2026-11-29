variable "settings" {
  type = object({
    job_enabled = bool
    replicas    = optional(number, 1)
    image       = optional(string)
    alerting = optional(object({
      threshold = optional(number, 100)
    }), {})
    labels = optional(map(string), {})
  })
}

variable "service" {
  type = object({
    hostname = string
    port     = number
  })
}

variable "dc" {
  type = list(string)
}
