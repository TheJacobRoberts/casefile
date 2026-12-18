terraform {
  required_version = ">= 1.9"

  # Local state on purpose (no backend): this stack lives for hours. The state
  # file is gitignored; see README.md.
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }
}

provider "aws" {
  region = var.region

  # Every resource that supports tags gets these, so the teardown check can look
  # for anything tagged project=casefile.
  default_tags {
    tags = {
      project   = "casefile"
      ephemeral = "true"
    }
  }
}
