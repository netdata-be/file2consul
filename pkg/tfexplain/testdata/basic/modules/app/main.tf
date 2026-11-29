locals {
  replicas  = var.settings.replicas
  threshold = var.settings.alerting.threshold
  hostname  = var.service.hostname
  labels    = var.settings.labels
  dc        = var.dc
}
