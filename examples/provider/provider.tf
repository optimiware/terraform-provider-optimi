terraform {
  required_providers {
    optimi = {
      source  = "optimiware/optimi"
      version = "~> 0.1"
    }
  }
}

provider "optimi" {
  # Or set OPTIMI_ENDPOINT, OPTIMI_TOKEN, OPTIMI_TENANT_ID, and OPTIMI_AUDIT_REASON.
  endpoint     = "https://my.optimi.com"
  audit_reason = "Managed by OpenTofu"
}
