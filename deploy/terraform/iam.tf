data "aws_iam_policy_document" "assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["ec2.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "instance" {
  name               = "casefile-demo-instance"
  assume_role_policy = data.aws_iam_policy_document.assume.json
}

# What Session Manager needs (agent registration, shell, port forwarding).
resource "aws_iam_role_policy_attachment" "ssm" {
  role       = aws_iam_role.instance.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

# Read the one source tarball, nothing else. No ECR: images are built on the
# instance.
data "aws_iam_policy_document" "bundle" {
  statement {
    actions   = ["s3:GetObject"]
    resources = [aws_s3_object.bundle.arn]
  }
}

resource "aws_iam_role_policy" "bundle" {
  name   = "read-source-bundle"
  role   = aws_iam_role.instance.id
  policy = data.aws_iam_policy_document.bundle.json
}

resource "aws_iam_instance_profile" "instance" {
  name = "casefile-demo-instance"
  role = aws_iam_role.instance.name
}
