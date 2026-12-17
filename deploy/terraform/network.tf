# A dedicated VPC, so nothing depends on the account's default VPC and destroy
# removes the network too. No NAT gateway (it costs money by the hour): the
# instance has a public IPv4 address for outbound traffic only. The security
# group has no ingress rule at all, so nothing can reach it from the internet;
# you reach it through SSM Session Manager port forwarding.

resource "aws_vpc" "this" {
  cidr_block           = "10.42.0.0/24"
  enable_dns_support   = true
  enable_dns_hostnames = true

  tags = { Name = "casefile-demo" }
}

resource "aws_internet_gateway" "this" {
  vpc_id = aws_vpc.this.id

  tags = { Name = "casefile-demo" }
}

data "aws_availability_zones" "available" {
  state = "available"
}

resource "aws_subnet" "public" {
  vpc_id                  = aws_vpc.this.id
  cidr_block              = "10.42.0.0/25"
  availability_zone       = data.aws_availability_zones.available.names[0]
  map_public_ip_on_launch = false

  tags = { Name = "casefile-demo-public" }
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.this.id

  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.this.id
  }

  tags = { Name = "casefile-demo-public" }
}

resource "aws_route_table_association" "public" {
  subnet_id      = aws_subnet.public.id
  route_table_id = aws_route_table.public.id
}

resource "aws_security_group" "instance" {
  name        = "casefile-demo"
  description = "casefile demo instance: no inbound rules, outbound web only"
  vpc_id      = aws_vpc.this.id

  tags = { Name = "casefile-demo" }
}

# Outbound only, and only web ports: SSM, package repositories, image
# registries and the Go module proxy are all HTTPS. DNS and time sync use the
# VPC resolver and the link-local time service, which security groups do not filter.
resource "aws_vpc_security_group_egress_rule" "https" {
  security_group_id = aws_security_group.instance.id
  description       = "HTTPS out"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
  cidr_ipv4         = "0.0.0.0/0"
}

resource "aws_vpc_security_group_egress_rule" "http" {
  security_group_id = aws_security_group.instance.id
  description       = "HTTP out (some package mirrors redirect through it)"
  ip_protocol       = "tcp"
  from_port         = 80
  to_port           = 80
  cidr_ipv4         = "0.0.0.0/0"
}
