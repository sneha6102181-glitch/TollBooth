# Tollbooth on AWS EKS: the production-shaped equivalent of the kind cluster, for cost
# estimates only (Infracost reads this HCL; nothing is ever applied).
#
#   kind (laptop)                       EKS (this module)
#   control plane                       aws_eks_cluster
#   platform pods                       node group "system"
#   llama.cpp chat pool, 1-3 replicas   node group "chat", 1-3 nodes
#   llama.cpp batch pool, 0-1           node group "batch", desired 0 (scale to zero)
#   Postgres StatefulSet                RDS for PostgreSQL
#   Valkey Deployment                   ElastiCache (Valkey)
#   NodePort :30080                     Network Load Balancer
#   Prometheus/Loki PVCs                gp3 EBS volumes
#   (Docker networking)                 VPC, 2 AZs, one NAT gateway

locals {
  name = "tollbooth"
  azs  = ["${var.region}a", "${var.region}b"]
  tags = { project = "tollbooth", purpose = "cost-estimate" }
}

# --- network ---------------------------------------------------------------------------
resource "aws_vpc" "this" {
  cidr_block           = "10.40.0.0/16"
  enable_dns_hostnames = true
  tags                 = local.tags
}

resource "aws_subnet" "private" {
  count             = 2
  vpc_id            = aws_vpc.this.id
  cidr_block        = cidrsubnet(aws_vpc.this.cidr_block, 4, count.index)
  availability_zone = local.azs[count.index]
  tags              = merge(local.tags, { "kubernetes.io/role/internal-elb" = "1" })
}

resource "aws_subnet" "public" {
  count             = 2
  vpc_id            = aws_vpc.this.id
  cidr_block        = cidrsubnet(aws_vpc.this.cidr_block, 4, count.index + 8)
  availability_zone = local.azs[count.index]
  tags              = merge(local.tags, { "kubernetes.io/role/elb" = "1" })
}

resource "aws_internet_gateway" "this" {
  vpc_id = aws_vpc.this.id
  tags   = local.tags
}

# One NAT gateway, not one per AZ: an AZ outage would cut egress (model pulls, GitHub
# for Argo CD) but not serving. Per-AZ NAT doubles this line item.
resource "aws_eip" "nat" {
  domain = "vpc"
  tags   = local.tags
}

resource "aws_nat_gateway" "this" {
  allocation_id = aws_eip.nat.id
  subnet_id     = aws_subnet.public[0].id
  tags          = local.tags
}

# --- EKS -------------------------------------------------------------------------------
data "aws_iam_policy_document" "eks_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["eks.amazonaws.com"]
    }
  }
}

data "aws_iam_policy_document" "node_assume" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["ec2.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "cluster" {
  name               = "${local.name}-cluster"
  assume_role_policy = data.aws_iam_policy_document.eks_assume.json
}

resource "aws_iam_role_policy_attachment" "cluster" {
  role       = aws_iam_role.cluster.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonEKSClusterPolicy"
}

resource "aws_iam_role" "node" {
  name               = "${local.name}-node"
  assume_role_policy = data.aws_iam_policy_document.node_assume.json
}

resource "aws_iam_role_policy_attachment" "node" {
  for_each = toset([
    "arn:aws:iam::aws:policy/AmazonEKSWorkerNodePolicy",
    "arn:aws:iam::aws:policy/AmazonEKS_CNI_Policy",
    "arn:aws:iam::aws:policy/AmazonEC2ContainerRegistryReadOnly",
  ])
  role       = aws_iam_role.node.name
  policy_arn = each.value
}

resource "aws_eks_cluster" "this" {
  name     = local.name
  role_arn = aws_iam_role.cluster.arn
  version  = "1.35"
  vpc_config {
    subnet_ids              = aws_subnet.private[*].id
    endpoint_private_access = true
    endpoint_public_access  = false
  }
  tags       = local.tags
  depends_on = [aws_iam_role_policy_attachment.cluster]
}

resource "aws_eks_node_group" "system" {
  cluster_name    = aws_eks_cluster.this.name
  node_group_name = "system"
  node_role_arn   = aws_iam_role.node.arn
  subnet_ids      = aws_subnet.private[*].id
  instance_types  = [var.system_nodes.instance_type]
  scaling_config {
    min_size     = var.system_nodes.count
    max_size     = var.system_nodes.count
    desired_size = var.system_nodes.count
  }
  tags       = local.tags
  depends_on = [aws_iam_role_policy_attachment.node]
}

# KEDA scales the pods; Karpenter or Cluster Autoscaler would follow with nodes. The
# estimate prices desired_size, i.e. the idle floor; peak hours come from usage.yml.
resource "aws_eks_node_group" "chat" {
  cluster_name    = aws_eks_cluster.this.name
  node_group_name = "chat"
  node_role_arn   = aws_iam_role.node.arn
  subnet_ids      = aws_subnet.private[*].id
  instance_types  = [var.chat_nodes.instance_type]
  scaling_config {
    min_size     = var.chat_nodes.min
    max_size     = var.chat_nodes.max
    desired_size = var.chat_nodes.desired
  }
  labels = { "tollbooth.dev/pool" = "chat" }
  taint {
    key    = "tollbooth.dev/pool"
    value  = "chat"
    effect = "NO_SCHEDULE"
  }
  tags       = local.tags
  depends_on = [aws_iam_role_policy_attachment.node]
}

resource "aws_eks_node_group" "batch" {
  cluster_name    = aws_eks_cluster.this.name
  node_group_name = "batch"
  node_role_arn   = aws_iam_role.node.arn
  subnet_ids      = aws_subnet.private[*].id
  instance_types  = [var.batch_nodes.instance_type]
  scaling_config {
    min_size     = 0
    max_size     = var.batch_nodes.max
    desired_size = 0
  }
  labels = { "tollbooth.dev/pool" = "batch" }
  taint {
    key    = "tollbooth.dev/pool"
    value  = "batch"
    effect = "NO_SCHEDULE"
  }
  tags       = local.tags
  depends_on = [aws_iam_role_policy_attachment.node]
}

# --- data stores -----------------------------------------------------------------------
resource "aws_db_subnet_group" "this" {
  name       = local.name
  subnet_ids = aws_subnet.private[*].id
}

resource "aws_db_instance" "postgres" {
  identifier                  = local.name
  engine                      = "postgres"
  engine_version              = "17"
  instance_class              = var.postgres_instance_class
  allocated_storage           = 20
  storage_type                = "gp3"
  db_subnet_group_name        = aws_db_subnet_group.this.name
  username                    = "tollbooth"
  manage_master_user_password = true # in Secrets Manager, never in state
  backup_retention_period     = 7
  skip_final_snapshot         = true
  tags                        = local.tags
}

resource "aws_elasticache_subnet_group" "this" {
  name       = local.name
  subnet_ids = aws_subnet.private[*].id
}

resource "aws_elasticache_replication_group" "valkey" {
  replication_group_id = local.name
  description          = "Tollbooth rate limits, budgets, response cache"
  engine               = "valkey"
  engine_version       = "8.0"
  node_type            = var.cache_node_type
  num_cache_clusters   = 1
  subnet_group_name    = aws_elasticache_subnet_group.this.name
  tags                 = local.tags
}

# --- ingress and storage ---------------------------------------------------------------
resource "aws_lb" "gateway" {
  name               = "${local.name}-gateway"
  load_balancer_type = "network"
  internal           = false
  subnets            = aws_subnet.public[*].id
  tags               = local.tags
}

resource "aws_ebs_volume" "observability" {
  for_each          = toset(["prometheus", "loki"])
  availability_zone = local.azs[0]
  size              = var.observability_volume_gb
  type              = "gp3"
  tags              = merge(local.tags, { name = each.key })
}
