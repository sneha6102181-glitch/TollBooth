# Never applied: this module exists so Infracost can price what Tollbooth would cost on
# AWS EKS, and so a pull request that changes it gets a cost diff and a policy check.
terraform {
  required_version = ">= 1.6"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.75"
    }
  }
}

provider "aws" {
  region = var.region
  # Lets `terraform validate` and Infracost run without AWS credentials.
  skip_credentials_validation = true
  skip_requesting_account_id  = true
  skip_metadata_api_check     = true
}
