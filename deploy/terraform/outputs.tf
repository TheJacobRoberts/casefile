output "instance_id" {
  description = "Target for SSM sessions (scripts/aws.sh reads this)."
  value       = aws_instance.demo.id
}

output "region" {
  description = "Region of the stack."
  value       = var.region
}

output "bundle_bucket" {
  description = "Bucket holding the source tarball."
  value       = aws_s3_bucket.bundle.id
}

output "next_steps" {
  description = "What to run next."
  value       = "scripts/aws.sh wait && scripts/aws.sh forward   (then, in another terminal) scripts/demo.sh aws"
}
