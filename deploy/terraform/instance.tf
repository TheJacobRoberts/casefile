# Current Amazon Linux 2023 (x86_64) AMI, from AWS's public SSM parameter, so no
# AMI ID is hard-coded. Reading it needs ssm:GetParameter in your own session.
data "aws_ssm_parameter" "al2023" {
  name = "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-x86_64"
}

resource "aws_instance" "demo" {
  ami                  = data.aws_ssm_parameter.al2023.insecure_value
  instance_type        = var.instance_type
  subnet_id            = aws_subnet.public.id
  iam_instance_profile = aws_iam_instance_profile.instance.name

  # Outbound only (the security group has no ingress); needed to reach SSM and
  # the registries without a NAT gateway.
  associate_public_ip_address = true
  vpc_security_group_ids      = [aws_security_group.instance.id]

  # Shutting down terminates (and deletes the volume), so the auto-terminate
  # timer in the user data also stops the billing.
  instance_initiated_shutdown_behavior = "terminate"
  monitoring                           = false

  # IMDSv2 only. A hop limit of 1 keeps the role credentials away from the
  # containers (their traffic takes an extra hop).
  metadata_options {
    http_endpoint               = "enabled"
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }

  # T3 instances launch in Unlimited credit mode by default (verify in the EC2
  # documentation), which bills surplus CPU credits. Standard throttles instead.
  # Only set for T types (t3.large, t4g and so on); other families have no credits.
  dynamic "credit_specification" {
    for_each = startswith(var.instance_type, "t") ? [1] : []
    content {
      cpu_credits = "standard"
    }
  }

  root_block_device {
    volume_type           = "gp3"
    volume_size           = var.root_volume_gb
    encrypted             = true
    delete_on_termination = true
  }

  user_data = templatefile("${path.module}/user-data.sh.tftpl", {
    bucket               = aws_s3_bucket.bundle.id
    key                  = aws_s3_object.bundle.key
    bundle_md5           = aws_s3_object.bundle.etag
    region               = var.region
    auto_terminate_hours = var.auto_terminate_hours
    compose_version      = "v5.8.1"
    compose_sha256       = "cf2713394ca63900da5d00e0be12045634cea93a504e1ab2f2ae24eed7f2d359"
    buildx_version       = "v0.39.1"
    buildx_sha256        = "903090816da68f8bc1a2ff5346dd163a5adacfce4548d003c75df42cd47a9bf4"
  })
  user_data_replace_on_change = true

  tags = { Name = "casefile-demo" }

  depends_on = [
    aws_iam_role_policy.bundle,
    aws_iam_role_policy_attachment.ssm,
    aws_route_table_association.public,
  ]
}
