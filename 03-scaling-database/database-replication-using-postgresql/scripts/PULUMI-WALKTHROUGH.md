# Pulumi AWS Script — Step-by-Step Walkthrough

A line-by-line explanation of `aws-python.py`, which provisions the AWS
infrastructure for a PostgreSQL master/replica cluster using Pulumi.

---

## Step 1: VPC — the isolated network (lines 6–12)

```python
vpc = aws.ec2.Vpc(
    'db-cluster-vpc',
    cidr_block='10.0.0.0/16',
    enable_dns_support=True,
    enable_dns_hostnames=True,
    tags={'Name': 'db-cluster-vpc'}
)
```

A **VPC** (Virtual Private Cloud) is your own private network inside AWS.
Think of it as the Docker bridge network (`pg-net`) from `docker-compose.yml`,
but at the AWS level.

- `cidr_block='10.0.0.0/16'` — this network owns IPs from `10.0.0.0` to
  `10.0.255.255` (65,536 addresses). The `/16` means the first 16 bits are
  the network prefix, the rest are for hosts.
- `enable_dns_support` / `enable_dns_hostnames` — lets instances inside the
  VPC resolve each other by hostname (like how Docker containers resolve
  `master` by name).

Without a VPC, you can't launch any instances. Everything else attaches to it.

---

## Step 2: Subnet — a slice of the VPC (lines 15–21)

```python
subnet = aws.ec2.Subnet(
    'db-cluster-subnet',
    vpc_id=vpc.id,
    cidr_block='10.0.1.0/24',
    map_public_ip_on_launch=True,
    tags={'Name': 'db-cluster-subnet'}
)
```

A **subnet** carves out a smaller IP range from the VPC. The VPC is `/16`
(65K IPs), this subnet is `/24` (256 IPs: `10.0.1.0` – `10.0.1.255`).

- `vpc_id=vpc.id` — attaches it to the VPC. Pulumi resolves `vpc.id`
  automatically once the VPC is created (this is a Pulumi **Output** — a
  value that doesn't exist yet at parse time).
- `map_public_ip_on_launch=True` — every EC2 instance in this subnet
  automatically gets a public IP so you can SSH in.

You could have multiple subnets (e.g., one per availability zone for high
availability), but this keeps it simple with one.

---

## Step 3: Internet Gateway — the door to the internet (lines 24–28)

```python
internet_gateway = aws.ec2.InternetGateway(
    'db-cluster-internet-gateway',
    vpc_id=vpc.id,
    tags={'Name': 'db-cluster-internet-gateway'}
)
```

A VPC is **fully isolated** by default — no internet access in or out. The
**Internet Gateway** (IGW) is the bridge between your VPC and the public
internet. Without it:

- You can't SSH into the instances
- The instances can't run `apt update` to install PostgreSQL
- No public IPs would work

The IGW itself is just a gateway object. It doesn't do anything until a route
table tells traffic to use it (next step).

---

## Step 4: Route Table — traffic routing rules (lines 31–41)

```python
route_table = aws.ec2.RouteTable(
    'db-cluster-route-table',
    vpc_id=vpc.id,
    routes=[
        aws.ec2.RouteTableRouteArgs(
            cidr_block='0.0.0.0/0',
            gateway_id=internet_gateway.id,
        )
    ],
    tags={'Name': 'db-cluster-route-table'}
)
```

A **route table** tells the subnet where to send traffic. This one has a
single rule:

- `cidr_block='0.0.0.0/0'` — matches **all** destinations (the default route)
- `gateway_id=internet_gateway.id` — send it through the IGW

So any traffic going outside the VPC (like to the internet) gets routed
through the gateway. Traffic between instances within the VPC stays internal
automatically — AWS handles that.

---

## Step 5: Route Table Association — link the table to the subnet (lines 44–48)

```python
route_table_association = aws.ec2.RouteTableAssociation(
    'db-cluster-route-table-association',
    subnet_id=subnet.id,
    route_table_id=route_table.id
)
```

The route table exists, but it's not attached to anything yet. This glues the
route table to the subnet. Now any instance launched in this subnet will use
these routing rules.

Without this association, the subnet would use the VPC's **main** route table
(which has no internet route by default).

---

## Step 6: Security Group — the firewall (lines 51–82)

```python
security_group = aws.ec2.SecurityGroup(
    'db-cluster-security-group',
    vpc_id=vpc.id,
    description="Database cluster security group",
    ingress=[
        aws.ec2.SecurityGroupIngressArgs(
            protocol='tcp',
            from_port=5432, to_port=5432,
            cidr_blocks=['10.0.0.0/16'],       # Postgres: VPC only
        ),
        aws.ec2.SecurityGroupIngressArgs(
            protocol='tcp',
            from_port=22, to_port=22,
            cidr_blocks=['0.0.0.0/0'],          # SSH: anywhere
        ),
    ],
    egress=[
        aws.ec2.SecurityGroupEgressArgs(
            protocol='-1',
            from_port=0, to_port=0,
            cidr_blocks=['0.0.0.0/0'],          # all outbound
        )
    ],
)
```

A **security group** is a per-instance firewall. This is the AWS equivalent
of `pg_hba.master.conf` — it controls who can connect.

**Ingress** (inbound):

| Port | Source         | Purpose                                          |
| ---- | -------------- | ------------------------------------------------ |
| 5432 | `10.0.0.0/16`  | Postgres — replicas can reach master, but not the internet |
| 22   | `0.0.0.0/0`    | SSH — you can log in from your laptop             |

**Egress** (outbound):

| Protocol | Destination  | Purpose                                    |
| -------- | ------------ | ------------------------------------------ |
| All (`-1`) | `0.0.0.0/0` | Unrestricted — instances can download packages |

---

## Step 7: User data — first-boot provisioning (lines 84–92)

```python
db_user_data = """#!/bin/bash
sudo apt update
sudo apt install -y postgresql postgresql-contrib
sudo systemctl start postgresql
sudo systemctl enable postgresql
"""
```

**User data** is a bash script that AWS runs once when the instance first
boots. This is the EC2 equivalent of the Docker image having PostgreSQL
pre-installed.

It only installs Postgres — it **does not** configure replication. That's the
gap you'd fill manually via SSH (or with Ansible) after `pulumi up`.

---

## Step 8: Master instance (lines 95–111)

```python
master_instances = []
for i in range(1):
    master = aws.ec2.Instance(
        f'master-{i}',
        instance_type='t2.micro',
        ami='ami-01811d4912b4ccb26',        # Ubuntu AMI (region-specific)
        subnet_id=subnet.id,
        key_name="db-cluster",              # pre-created SSH key pair
        vpc_security_group_ids=[security_group.id],
        associate_public_ip_address=True,
        private_ip=f'10.0.1.1{i}',          # master-0 → 10.0.1.10
        user_data=db_user_data,
        tags={'Name': f'master-{i}'}
    )
    master_instances.append(master)
```

Creates **1 master** EC2 instance (`range(1)`).

- `instance_type='t2.micro'` — smallest instance, fine for testing.
- `ami=...` — the Amazon Machine Image (OS template). AMI IDs are
  **region-specific** — this one only works in the region it was published for.
- `key_name="db-cluster"` — references an SSH key pair you must create
  beforehand in the AWS console. It injects the public key so you can SSH in.
- `private_ip='10.0.1.10'` — pins the master to a fixed IP. Replicas need
  this address to find the master for WAL streaming.

The loop makes it easy to scale to multiple masters later by changing the
number.

---

## Step 9: Replica instances (lines 114–128)

```python
replica_instances = []
for i in range(2):
    replica = aws.ec2.Instance(
        f'replica-{i}',
        instance_type='t2.micro',
        ami='ami-01811d4912b4ccb26',
        subnet_id=subnet.id,
        key_name="db-cluster",
        vpc_security_group_ids=[security_group.id],
        associate_public_ip_address=True,
        private_ip=f'10.0.1.2{i}',          # replica-0 → 10.0.1.20
        user_data=db_user_data,              # replica-1 → 10.0.1.21
        tags={'Name': f'replica-{i}'}
    )
    replica_instances.append(replica)
```

Identical structure, creates **2 replicas** (`range(2)`) with IPs `10.0.1.20`
and `10.0.1.21`. Same AMI, same user data, same security group. Only the name
tags and IP addresses differ.

After `pulumi up`, you'd SSH into these and configure Postgres replication —
`pg_basebackup`, `primary_conninfo` pointing to `10.0.1.10`, etc.

---

## Step 10: Export IPs (lines 131–143)

```python
pulumi.export('master_public_ips', master_public_ips)
pulumi.export('master_private_ips', master_private_ips)
pulumi.export('replica_public_ips', replica_public_ips)
pulumi.export('replica_private_ips', replica_private_ips)
pulumi.export('vpc_id', vpc.id)
pulumi.export('subnet_id', subnet.id)
```

`pulumi.export()` makes values visible in the CLI output after `pulumi up`:

```
Outputs:
    master_public_ips : ["54.123.45.67"]
    master_private_ips: ["10.0.1.10"]
    replica_public_ips: ["54.123.45.68", "54.123.45.69"]
    vpc_id            : "vpc-0abc123..."
    subnet_id         : "subnet-0def456..."
```

Public IPs are AWS-assigned (dynamic), so you need them exported to know
where to SSH. Private IPs are the fixed ones you set.

---

## Step 11: SSH config generation (lines 146–175)

```python
def create_config_file(args):
    ip_list = args[:len(args)//2]
    hostname_list = args[len(args)//2:]

    config_content = ""
    for hostname, ip in zip(hostname_list, ip_list):
        config_content += f"Host {hostname}\n"
        config_content += f"    HostName {ip}\n"
        config_content += f"    User ubuntu\n"
        config_content += f"    IdentityFile ~/.ssh/db-cluster.id_rsa\n\n"

    config_path = os.path.expanduser("~/.ssh/config")
    with open(config_path, "w") as config_file:
        config_file.write(config_content)

all_ips = [master.public_ip for master in master_instances] + \
          [replica.public_ip for replica in replica_instances]

all_hostnames = [master.tags["Name"] for master in master_instances] + \
                [replica.tags["Name"] for replica in replica_instances]

combined_output = all_ips + all_hostnames

pulumi.Output.all(*combined_output).apply(create_config_file)
```

This is the cleverest part. The problem: public IPs don't exist until AWS
creates the instances, but you want to SSH by name instead of remembering IPs.

**How it works:**

1. `all_ips` — collects the `public_ip` **Output** from every instance (these
   are promises, not actual strings yet).
2. `all_hostnames` — collects the `Name` tags (`master-0`, `replica-0`,
   `replica-1`) — also Outputs.
3. Both lists are concatenated into `combined_output` — a flat list like
   `[ip0, ip1, ip2, name0, name1, name2]`.
4. `pulumi.Output.all(*combined_output)` — waits for **every** Output to
   resolve (instances created, IPs assigned).
5. `.apply(create_config_file)` — runs the callback with the resolved values.
6. The callback splits the flat list in half (first half = IPs, second half =
   hostnames), then writes `~/.ssh/config`.

The resulting file:

```
Host master-0
    HostName 54.123.45.67
    User ubuntu
    IdentityFile ~/.ssh/db-cluster.id_rsa

Host replica-0
    HostName 54.123.45.68
    User ubuntu
    IdentityFile ~/.ssh/db-cluster.id_rsa

Host replica-1
    HostName 54.123.45.69
    User ubuntu
    IdentityFile ~/.ssh/db-cluster.id_rsa
```

Now you just type `ssh master-0` and it works.

---

## The full flow visualized

```
pulumi up
  │
  ├─ 1. VPC              (the network)
  ├─ 2. Subnet           (IP range within the network)
  ├─ 3. Internet Gateway  (internet access)
  ├─ 4. Route Table       (traffic rules → use the IGW)
  ├─ 5. RT Association    (apply rules to the subnet)
  ├─ 6. Security Group    (firewall: 5432 internal, 22 public)
  │
  ├─ 7. master-0 EC2     (10.0.1.10, installs Postgres)
  ├─ 8. replica-0 EC2    (10.0.1.20, installs Postgres)
  ├─ 9. replica-1 EC2    (10.0.1.21, installs Postgres)
  │
  ├─ 10. Export IPs       (printed to terminal)
  └─ 11. Write SSH config (so you can `ssh master-0`)

  ─── then manually ───

  SSH in → configure wal_level, pg_hba, replicator role, pg_basebackup
```

---

## How Pulumi gets AWS credentials

The scripts contain no credentials. Pulumi delegates to the AWS SDK's default
credential chain, which checks in this order (first match wins):

| Priority | Source                   | How to set it                                 |
| -------- | ------------------------ | --------------------------------------------- |
| 1        | Environment variables    | `export AWS_ACCESS_KEY_ID=... AWS_SECRET_ACCESS_KEY=...` |
| 2        | Pulumi config            | `pulumi config set aws:accessKey ... --secret` |
| 3        | Shared credentials file  | `~/.aws/credentials` (via `aws configure`)    |
| 4        | Shared config file       | `~/.aws/config` (profiles, SSO, role assumption) |
| 5        | EC2 instance metadata    | Automatic if running on EC2 with an IAM role  |
| 6        | ECS task role            | Automatic if running in ECS with a task role  |

Most common for local development:

```bash
aws configure          # writes ~/.aws/credentials
pulumi up              # picks it up automatically
```

The region follows the same pattern — set via `pulumi config set aws:region`,
`AWS_REGION` env var, or the default profile in `~/.aws/config`.
