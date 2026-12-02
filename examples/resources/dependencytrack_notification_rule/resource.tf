# On Dependency-Track v4, set publisher_class = "org.dependencytrack.notification.publisher.SlackPublisher" instead of extension_name.
resource "dependencytrack_notification_publisher" "slack" {
  name               = "Slack"
  extension_name     = "slack"
  template_mime_type = "application/json"
  template           = file("slack.json.peb")
}

# The webhook URL is a secret, so read it ephemerally and pass it write-only to keep it out of plan and state.
ephemeral "vault_kv_secret_v2" "slack" {
  mount = "secret"
  name  = "dependency-track/slack"
}

locals {
  slack_config = jsonencode({ destinationUrl = ephemeral.vault_kv_secret_v2.slack.data["webhookUrl"] })
}

resource "dependencytrack_notification_rule" "vulnerabilities" {
  name               = "New vulnerabilities"
  publisher_id       = dependencytrack_notification_publisher.slack.id
  scope              = "PORTFOLIO"
  notification_level = "INFORMATIONAL"
  notify_on          = ["NEW_VULNERABILITY"]

  publisher_config_wo = local.slack_config
  # Bump this when the webhook changes, or Terraform won't send the new one.
  publisher_config_wo_version = 1
}
