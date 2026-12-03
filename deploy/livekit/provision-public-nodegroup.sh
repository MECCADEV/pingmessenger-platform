#!/usr/bin/env bash
set -euo pipefail

: "${AWS_PROFILE:=chainsystems}"
: "${AWS_REGION:=ap-south-1}"
: "${EKS_CLUSTER:=shark}"
: "${PUBLIC_SUBNETS:=subnet-01681c53a75ea26c7,subnet-0a59ebe306892fbfc,subnet-070bfc77d46d5612b}"
: "${SOURCE_NODEGROUP:=worker-nodes-primary-v2}"
: "${LIVEKIT_NODEGROUP:=video-calls-media-public}"

aws_cli=(aws --profile "$AWS_PROFILE" --region "$AWS_REGION")
cluster_json=$("${aws_cli[@]}" eks describe-cluster --name "$EKS_CLUSTER" --output json)
vpc_id=$(jq -r '.cluster.resourcesVpcConfig.vpcId' <<<"$cluster_json")
cluster_sg=$(jq -r '.cluster.resourcesVpcConfig.clusterSecurityGroupId' <<<"$cluster_json")
role_arn=$("${aws_cli[@]}" eks describe-nodegroup --cluster-name "$EKS_CLUSTER" --nodegroup-name "$SOURCE_NODEGROUP" --query 'nodegroup.nodeRole' --output text)
asg_name=$("${aws_cli[@]}" eks describe-nodegroup --cluster-name "$EKS_CLUSTER" --nodegroup-name "$SOURCE_NODEGROUP" --query 'nodegroup.resources.autoScalingGroups[0].name' --output text)
instance_id=$("${aws_cli[@]}" autoscaling describe-auto-scaling-groups --auto-scaling-group-names "$asg_name" --query 'AutoScalingGroups[0].Instances[0].InstanceId' --output text)
node_sg=$("${aws_cli[@]}" ec2 describe-instances --instance-ids "$instance_id" --query 'Reservations[0].Instances[0].SecurityGroups[0].GroupId' --output text)
if [[ -z "$role_arn" || "$role_arn" == None || -z "$node_sg" || "$node_sg" == None ]]; then
  echo "Could not discover the source node role and security group" >&2
  exit 1
fi

media_sg=$("${aws_cli[@]}" ec2 describe-security-groups --filters "Name=group-name,Values=${EKS_CLUSTER}-livekit-media" "Name=vpc-id,Values=${vpc_id}" --query 'SecurityGroups[0].GroupId' --output text)
if [[ -z "$media_sg" || "$media_sg" == None ]]; then
  media_sg=$("${aws_cli[@]}" ec2 create-security-group --group-name "${EKS_CLUSTER}-livekit-media" --description "LiveKit public media ports, attached only to dedicated call nodes" --vpc-id "$vpc_id" --query GroupId --output text)
  "${aws_cli[@]}" ec2 create-tags --resources "$media_sg" --tags Key=Name,Value="${EKS_CLUSTER}-livekit-media" Key=ManagedBy,Value=pingmessenger-video-calls >/dev/null
fi

ensure_ingress() {
  local protocol="$1" from="$2" to="$3" source="$4" description="$5"
  local found
  found=$("${aws_cli[@]}" ec2 describe-security-groups --group-ids "$media_sg" --query "SecurityGroups[0].IpPermissions[?IpProtocol=='${protocol}' && FromPort==\`${from}\` && ToPort==\`${to}\`].{cidr:IpRanges[0].CidrIp,group:UserIdGroupPairs[0].GroupId}" --output json)
  if [[ "$source" == group:* ]]; then
    jq -e --arg group "${source#group:}" 'any(.[]; .group == $group)' <<<"$found" >/dev/null && return
    "${aws_cli[@]}" ec2 authorize-security-group-ingress --group-id "$media_sg" --ip-permissions "[{\"IpProtocol\":\"${protocol}\",\"FromPort\":${from},\"ToPort\":${to},\"UserIdGroupPairs\":[{\"GroupId\":\"${source#group:}\",\"Description\":\"${description}\"}]}]" >/dev/null
  else
    jq -e --arg cidr "$source" 'any(.[]; .cidr == $cidr)' <<<"$found" >/dev/null && return
    "${aws_cli[@]}" ec2 authorize-security-group-ingress --group-id "$media_sg" --ip-permissions "[{\"IpProtocol\":\"${protocol}\",\"FromPort\":${from},\"ToPort\":${to},\"IpRanges\":[{\"CidrIp\":\"${source}\",\"Description\":\"${description}\"}]}]" >/dev/null
  fi
}

ensure_ingress tcp 7880 7880 "group:${node_sg}" "LiveKit signaling from cluster nodes"
ensure_ingress tcp 7881 7881 0.0.0.0/0 "LiveKit ICE over TCP"
ensure_ingress udp 50000 60000 0.0.0.0/0 "LiveKit WebRTC media over UDP"

launch_template_name="${EKS_CLUSTER}-livekit-media-public"
launch_template_id=$("${aws_cli[@]}" ec2 describe-launch-templates --filters "Name=launch-template-name,Values=${launch_template_name}" --query 'LaunchTemplates[0].LaunchTemplateId' --output text)
if [[ -z "$launch_template_id" || "$launch_template_id" == None ]]; then
  launch_template_data=$(jq -cn --arg node "$node_sg" --arg cluster "$cluster_sg" --arg media "$media_sg" '{NetworkInterfaces:[{DeviceIndex:0,AssociatePublicIpAddress:true,Groups:[$node,$cluster,$media]}],MetadataOptions:{HttpTokens:"required",HttpEndpoint:"enabled",HttpPutResponseHopLimit:2}}')
  launch_template_id=$("${aws_cli[@]}" ec2 create-launch-template --launch-template-name "$launch_template_name" --version-description "Dedicated public LiveKit media nodes" --launch-template-data "$launch_template_data" --query 'LaunchTemplate.LaunchTemplateId' --output text)
  "${aws_cli[@]}" ec2 create-tags --resources "$launch_template_id" --tags Key=Name,Value="$launch_template_name" Key=ManagedBy,Value=pingmessenger-video-calls >/dev/null
fi

nodegroup_status=$("${aws_cli[@]}" eks describe-nodegroup --cluster-name "$EKS_CLUSTER" --nodegroup-name "$LIVEKIT_NODEGROUP" --query 'nodegroup.status' --output text 2>/dev/null || true)
if [[ -z "$nodegroup_status" || "$nodegroup_status" == None ]]; then
  IFS=, read -r -a subnets <<<"$PUBLIC_SUBNETS"
  taints_file=$(mktemp)
  trap 'rm -f "$taints_file"' EXIT
  printf '%s\n' '[{"key":"dedicated","value":"livekit","effect":"NO_SCHEDULE"}]' >"$taints_file"
  "${aws_cli[@]}" eks create-nodegroup \
    --cluster-name "$EKS_CLUSTER" \
    --nodegroup-name "$LIVEKIT_NODEGROUP" \
    --node-role "$role_arn" \
    --subnets "${subnets[@]}" \
    --instance-types m7i.large \
    --ami-type AL2023_x86_64_STANDARD \
    --capacity-type ON_DEMAND \
    --scaling-config minSize=1,maxSize=1,desiredSize=1 \
    --labels role=livekit \
    --taints "file://${taints_file}" \
    --launch-template "id=${launch_template_id},version=1" \
    --tags ManagedBy=pingmessenger-video-calls,Workload=livekit >/dev/null
fi

for _ in $(seq 1 90); do
  nodegroup_status=$("${aws_cli[@]}" eks describe-nodegroup --cluster-name "$EKS_CLUSTER" --nodegroup-name "$LIVEKIT_NODEGROUP" --query 'nodegroup.status' --output text)
  case "$nodegroup_status" in
    ACTIVE) echo "Dedicated LiveKit node group is ACTIVE; media security group ${media_sg}."; exit 0 ;;
    CREATE_FAILED|DEGRADED|DELETE_FAILED|UPDATE_FAILED) echo "Node group entered ${nodegroup_status}." >&2; exit 1 ;;
  esac
  sleep 20
done
echo "Timed out waiting for node group; last status: ${nodegroup_status}" >&2
exit 1
