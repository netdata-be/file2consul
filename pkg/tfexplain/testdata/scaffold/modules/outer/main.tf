variable "settings" {}

module "inner" {
  source = "../inner"
  job    = var.settings
}
