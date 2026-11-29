variable "job" {
  type = object({
    job_enabled = bool
    vault_path = object({
      mount_point = string
      path        = string
      secret      = string
    })
    image = object({
      name = string
      tag  = optional(string, "latest")
    })
  })
}
