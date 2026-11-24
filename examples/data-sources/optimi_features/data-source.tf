# List all catalog features available on the Optimi Platform installation.
data "optimi_features" "all" {}

output "feature_keys" {
  value = [for f in data.optimi_features.all.features : f.key]
}
