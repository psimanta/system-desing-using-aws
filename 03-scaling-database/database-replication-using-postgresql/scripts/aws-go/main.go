package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/ec2"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

func main() {
	pulumi.Run(func(ctx *pulumi.Context) error {

		// VPC
		vpc, err := ec2.NewVpc(ctx, "db-cluster-vpc", &ec2.VpcArgs{
			CidrBlock:          pulumi.String("10.0.0.0/16"),
			EnableDnsSupport:   pulumi.Bool(true),
			EnableDnsHostnames: pulumi.Bool(true),
			Tags:               pulumi.StringMap{"Name": pulumi.String("db-cluster-vpc")},
		})
		if err != nil {
			return err
		}

		// Subnet
		subnet, err := ec2.NewSubnet(ctx, "db-cluster-subnet", &ec2.SubnetArgs{
			VpcId:               vpc.ID(),
			CidrBlock:           pulumi.String("10.0.1.0/24"),
			MapPublicIpOnLaunch: pulumi.Bool(true),
			Tags:                pulumi.StringMap{"Name": pulumi.String("db-cluster-subnet")},
		})
		if err != nil {
			return err
		}

		// Internet Gateway
		igw, err := ec2.NewInternetGateway(ctx, "db-cluster-internet-gateway", &ec2.InternetGatewayArgs{
			VpcId: vpc.ID(),
			Tags:  pulumi.StringMap{"Name": pulumi.String("db-cluster-internet-gateway")},
		})
		if err != nil {
			return err
		}

		// Route Table
		rt, err := ec2.NewRouteTable(ctx, "db-cluster-route-table", &ec2.RouteTableArgs{
			VpcId: vpc.ID(),
			Routes: ec2.RouteTableRouteArray{
				&ec2.RouteTableRouteArgs{
					CidrBlock: pulumi.String("0.0.0.0/0"),
					GatewayId: igw.ID(),
				},
			},
			Tags: pulumi.StringMap{"Name": pulumi.String("db-cluster-route-table")},
		})
		if err != nil {
			return err
		}

		// Route Table ↔ Subnet association
		_, err = ec2.NewRouteTableAssociation(ctx, "db-cluster-route-table-association", &ec2.RouteTableAssociationArgs{
			SubnetId:     subnet.ID(),
			RouteTableId: rt.ID(),
		})
		if err != nil {
			return err
		}

		// Security Group
		sg, err := ec2.NewSecurityGroup(ctx, "db-cluster-security-group", &ec2.SecurityGroupArgs{
			VpcId:       vpc.ID(),
			Description: pulumi.String("Database cluster security group"),
			Ingress: ec2.SecurityGroupIngressArray{
				&ec2.SecurityGroupIngressArgs{
					Protocol:   pulumi.String("tcp"),
					FromPort:   pulumi.Int(5432),
					ToPort:     pulumi.Int(5432),
					CidrBlocks: pulumi.StringArray{pulumi.String("10.0.0.0/16")},
				},
				&ec2.SecurityGroupIngressArgs{
					Protocol:   pulumi.String("tcp"),
					FromPort:   pulumi.Int(22),
					ToPort:     pulumi.Int(22),
					CidrBlocks: pulumi.StringArray{pulumi.String("0.0.0.0/0")},
				},
			},
			Egress: ec2.SecurityGroupEgressArray{
				&ec2.SecurityGroupEgressArgs{
					Protocol:   pulumi.String("-1"),
					FromPort:   pulumi.Int(0),
					ToPort:     pulumi.Int(0),
					CidrBlocks: pulumi.StringArray{pulumi.String("0.0.0.0/0")},
				},
			},
			Tags: pulumi.StringMap{"Name": pulumi.String("db-cluster-security-group")},
		})
		if err != nil {
			return err
		}

		// User data: install PostgreSQL on first boot
		dbUserData := `#!/bin/bash
sudo apt update
sudo apt install -y postgresql postgresql-contrib
sudo systemctl start postgresql
sudo systemctl enable postgresql
`

		// Master instances
		const masterCount = 1
		const replicaCount = 2

		masterInstances := make([]*ec2.Instance, 0, masterCount)
		for i := 0; i < masterCount; i++ {
			name := fmt.Sprintf("master-%d", i)
			master, err := ec2.NewInstance(ctx, name, &ec2.InstanceArgs{
				InstanceType:          pulumi.String("t2.micro"),
				Ami:                   pulumi.String("ami-01811d4912b4ccb26"), // Update with correct Ubuntu AMI
				SubnetId:              subnet.ID(),
				KeyName:               pulumi.String("db-cluster"),
				VpcSecurityGroupIds:   pulumi.StringArray{sg.ID()},
				AssociatePublicIpAddress: pulumi.Bool(true),
				PrivateIp:            pulumi.String(fmt.Sprintf("10.0.1.1%d", i)),
				UserData:              pulumi.String(dbUserData),
				Tags:                  pulumi.StringMap{"Name": pulumi.String(name)},
			})
			if err != nil {
				return err
			}
			masterInstances = append(masterInstances, master)
		}

		// Replica instances
		replicaInstances := make([]*ec2.Instance, 0, replicaCount)
		for i := 0; i < replicaCount; i++ {
			name := fmt.Sprintf("replica-%d", i)
			replica, err := ec2.NewInstance(ctx, name, &ec2.InstanceArgs{
				InstanceType:          pulumi.String("t2.micro"),
				Ami:                   pulumi.String("ami-01811d4912b4ccb26"),
				SubnetId:              subnet.ID(),
				KeyName:               pulumi.String("db-cluster"),
				VpcSecurityGroupIds:   pulumi.StringArray{sg.ID()},
				AssociatePublicIpAddress: pulumi.Bool(true),
				PrivateIp:            pulumi.String(fmt.Sprintf("10.0.1.2%d", i)),
				UserData:              pulumi.String(dbUserData),
				Tags:                  pulumi.StringMap{"Name": pulumi.String(name)},
			})
			if err != nil {
				return err
			}
			replicaInstances = append(replicaInstances, replica)
		}

		// Export IPs
		ctx.Export("master_public_ips", pulumi.ToStringArray(collectIPs(masterInstances, true)))
		ctx.Export("master_private_ips", pulumi.ToStringArray(collectIPs(masterInstances, false)))
		ctx.Export("replica_public_ips", pulumi.ToStringArray(collectIPs(replicaInstances, true)))
		ctx.Export("replica_private_ips", pulumi.ToStringArray(collectIPs(replicaInstances, false)))
		ctx.Export("vpc_id", vpc.ID())
		ctx.Export("subnet_id", subnet.ID())

		// Generate SSH config file once all instances are ready
		var allPublicIPs []pulumi.StringOutput
		var allNames []string
		for i, inst := range masterInstances {
			allPublicIPs = append(allPublicIPs, inst.PublicIp)
			allNames = append(allNames, fmt.Sprintf("master-%d", i))
		}
		for i, inst := range replicaInstances {
			allPublicIPs = append(allPublicIPs, inst.PublicIp)
			allNames = append(allNames, fmt.Sprintf("replica-%d", i))
		}

		ipOutputs := make([]interface{}, len(allPublicIPs))
		for i, ip := range allPublicIPs {
			ipOutputs[i] = ip
		}

		pulumi.All(ipOutputs...).ApplyT(func(args []interface{}) error {
			var b strings.Builder
			for i, arg := range args {
				ip := arg.(string)
				hostname := allNames[i]
				fmt.Fprintf(&b, "Host %s\n", hostname)
				fmt.Fprintf(&b, "    HostName %s\n", ip)
				fmt.Fprintf(&b, "    User ubuntu\n")
				fmt.Fprintf(&b, "    IdentityFile ~/.ssh/db-cluster.id_rsa\n\n")
			}

			home, _ := os.UserHomeDir()
			return os.WriteFile(home+"/.ssh/config", []byte(b.String()), 0644)
		})

		return nil
	})
}

func collectIPs(instances []*ec2.Instance, public bool) []pulumi.StringInput {
	ips := make([]pulumi.StringInput, len(instances))
	for i, inst := range instances {
		if public {
			ips[i] = inst.PublicIp
		} else {
			ips[i] = inst.PrivateIp
		}
	}
	return ips
}
