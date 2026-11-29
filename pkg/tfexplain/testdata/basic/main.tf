locals {
  dc     = var.nomad.datacenter
  region = "${var.nomad.region}-${var.region}"
  env    = var.env
}

module "app" {
  count    = var.app.job_enabled ? 1 : 0
  source   = "./modules/app"
  settings = var.app
  service  = var.app.service
  dc       = local.dc
}

module "remote" {
  source   = "git::https://example.org/modules/remote.git"
  settings = var.tags
}

# Disabled: its missing attributes and arguments must not be problems.
module "off" {
  count    = var.feature.enabled ? 1 : 0
  source   = "./modules/app"
  settings = var.feature
}
