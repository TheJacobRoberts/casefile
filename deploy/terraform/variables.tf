variable "region" {
  description = "AWS region for everything in this stack."
  type        = string
  default     = "eu-north-1"
}

variable "budget_email" {
  description = "Email address that receives the budget alerts. Required, no default: put it in terraform.tfvars (gitignored)."
  type        = string

  validation {
    condition     = can(regex("^[^@\\s]+@[^@\\s]+\\.[^@\\s]+$", var.budget_email))
    error_message = "budget_email must be an email address."
  }
}

variable "budget_limit_usd" {
  description = "Monthly cost budget in USD. Alerts at 50% and 100% of actual spend and 100% of forecast spend."
  type        = number
  default     = 5

  validation {
    condition     = var.budget_limit_usd > 0
    error_message = "budget_limit_usd must be positive."
  }
}

variable "instance_type" {
  description = "EC2 instance type (x86_64, 8 GiB or more: the whole Compose stack runs on it). m7i-flex.large is the default because free-plan accounts may restrict instance types (it was allowed on the account used for the first apply); t3.large is the cheaper alternative. T types are set to standard credits so they cannot incur Unlimited surplus charges."
  type        = string
  default     = "m7i-flex.large"
}

variable "root_volume_gb" {
  description = "Size of the encrypted gp3 root volume in GiB. Images and Go build layers need about 10 GiB."
  type        = number
  default     = 30
}

variable "auto_terminate_hours" {
  description = "The instance shuts itself down (and, because shutdown behaviour is terminate, is deleted with its volume) after this many hours, in case you forget to destroy. 0 disables it."
  type        = number
  default     = 6

  validation {
    condition     = var.auto_terminate_hours >= 0 && var.auto_terminate_hours == floor(var.auto_terminate_hours)
    error_message = "auto_terminate_hours must be a whole number, 0 or more."
  }
}

variable "source_bundle" {
  description = "Path (relative to this directory) of the source tarball that `make aws-bundle` writes from the committed git HEAD."
  type        = string
  default     = "build/casefile-src.tar.gz"
}
