# A monthly cost budget with three email alerts. Budget data lags real usage
# (AWS refreshes it a few times a day), so this is a safety net, not a stop:
# destroying the stack the same day is the control. The forecast alert needs
# some usage history and may not fire in a brand-new account.
resource "aws_budgets_budget" "monthly" {
  name         = "casefile-demo-monthly"
  budget_type  = "COST"
  limit_amount = tostring(var.budget_limit_usd)
  limit_unit   = "USD"
  time_unit    = "MONTHLY"

  # Count usage before credits, otherwise free-plan credits would keep the
  # actual spend at zero and the alerts could never fire.
  cost_types {
    include_credit = false
    include_refund = false
  }

  notification {
    comparison_operator        = "GREATER_THAN"
    threshold                  = 50
    threshold_type             = "PERCENTAGE"
    notification_type          = "ACTUAL"
    subscriber_email_addresses = [var.budget_email]
  }

  notification {
    comparison_operator        = "GREATER_THAN"
    threshold                  = 100
    threshold_type             = "PERCENTAGE"
    notification_type          = "ACTUAL"
    subscriber_email_addresses = [var.budget_email]
  }

  notification {
    comparison_operator        = "GREATER_THAN"
    threshold                  = 100
    threshold_type             = "PERCENTAGE"
    notification_type          = "FORECASTED"
    subscriber_email_addresses = [var.budget_email]
  }
}
