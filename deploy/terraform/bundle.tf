# The source the instance builds its images from: a tarball of the committed
# git HEAD (make aws-bundle), uploaded to a private bucket the instance role can
# read. Nothing secret is in it (git archive carries only tracked files), and no
# registry or git credentials are needed on the instance.

resource "aws_s3_bucket" "bundle" {
  bucket_prefix = "casefile-demo-src-"
  force_destroy = true # destroy must succeed with the object still in it
}

resource "aws_s3_bucket_public_access_block" "bundle" {
  bucket                  = aws_s3_bucket.bundle.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_object" "bundle" {
  bucket = aws_s3_bucket.bundle.id
  key    = "casefile-src.tar.gz"
  source = var.source_bundle
  etag   = try(filemd5(var.source_bundle), null)

  lifecycle {
    precondition {
      condition     = fileexists(var.source_bundle)
      error_message = "The source bundle ${var.source_bundle} does not exist. Run `make aws-bundle` first."
    }
  }
}
