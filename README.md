# Process-native orchestrator

## Dependencies

### Process-native

```bash
# vm-master
sudo apt update
sudo apt install build-essential golang-1.27
export PATH=$PATH:/usr/local/go-1.27/bin
go version
```

```bash
# vm-worker-p
sudo apt update
curl -fsSL https://deb.nodesource.com/setup_26.x | sudo bash -
sudo apt install nodejs
node --version
```

### k3s

```bash
# vm-master
sudo apt update
sudo apt install docker.io jq sysstat bc
echo '{ "insecure-registries": ["<MASTER_IP>:5000"] }' | sudo tee /etc/docker/daemon.json
sudo systemctl restart docker
```

## Build

### Process-native

```bash
# vm-master
make -C orchestrator build
sudo install -m 0755 orchestrator/bin/orchestrator /usr/local/bin/orchestrator
```

```bash
# vm-worker-p
make -C orchestrator build
sudo install -m 0755 orchestrator/bin/orchestrator /usr/local/bin/orchestrator
```

### k3s

```bash
# vm-master
sudo docker run -d --restart=always --name registry -p 5000:5000 registry:2
sudo docker build -t <MASTER_IP>:5000/mock-api:v1 mock-api
sudo docker build -t <MASTER_IP>:5000/mock-api:v2 mock-api
sudo docker push <MASTER_IP>:5000/mock-api:v1
sudo docker push <MASTER_IP>:5000/mock-api:v2
curl http://<MASTER_IP>:5000/v2/mock-api/tags/list
```

## Configuration

### Process-native

```bash
# vm-master
openssl rand -hex 32                        # copy <TOKEN>
sudo mkdir /etc/orchestrator
sudo install -m 0600 configs/process-native/controller.env.example /etc/orchestrator/controller.env
sudo vim /etc/orchestrator/controller.env   # set ORCHESTRATOR_TOKEN to <TOKEN>
```

```bash
# vm-worker-p
sudo mkdir -p /etc/orchestrator
sudo install -m 0600 /tmp/agent.env.example /etc/orchestrator/agent.env
sudo vim /etc/orchestrator/agent.env
# set ORCHESTRATOR_CONTROLLER
# set ORCHESTRATOR_TOKEN to <TOKEN>
# set ORCHESTRATOR_ID
```

### k3s

```bash
# vm-master
openssl rand -hex 32                    # copy <K3S_TOKEN>
sudo install -D -m 0600 configs/k3s/server.yaml /etc/rancher/k3s/config.yaml
sudo vim /etc/rancher/k3s/config.yaml   # set <MASTER_IP> and <K3S_TOKEN>
```

```bash
# vm-worker-k
sudo install -D -m 0600 configs/k3s/agent.yaml /etc/rancher/k3s/config.yaml
sudo vim /etc/rancher/k3s/config.yaml         # set <MASTER_IP>, <K3S_TOKEN> and <WORKER_K_IP>
sudo install -D -m 0644 configs/k3s/registries.yaml /etc/rancher/k3s/registries.yaml
sudo vim /etc/rancher/k3s/registries.yaml     # set <MASTER_IP>
```

## Start

### Process-native

```bash
# vm-master
orchestrator start controller
```

```bash
# vm-worker-p
orchestrator start agent
```

```bash
# vm-master
sudo orchestrator nodes list
sudo orchestrator apps apply mock-api configs/process-native/mock-api-v1.yaml
sudo orchestrator apps list
sudo orchestrator apps show mock-api
sudo orchestrator instances list
sudo orchestrator events
sudo orchestrator apps delete mock-api
```

### k3s

```bash
# vm-master
curl -sfL https://get.k3s.io | sh -s - server
kubectl get nodes -o wide
```

```bash
# vm-worker-k
curl -sfL https://get.k3s.io | sh -s - agent
sudo k3s crictl pull <MASTER_IP>:5000/mock-api:v1
```

```bash
# vm-master
kubectl get nodes -o wide
kubectl apply -f configs/k3s/service.yaml
sudo vim configs/k3s/deployment-v1.yaml              # set <MASTER_IP>
kubectl apply -f configs/k3s/deployment-v1.yaml
kubectl rollout status deploy/mock-api
kubectl get deploy,pods,svc -o wide
curl -si http://<WORKER_K_IP>:30000/ping
kubectl delete deploy mock-api
```

## Evaluation

### Dependencies

```bash
# vm-master
sudo apt install jq
ssh-keygen -t ed25519
cat ~/.ssh/id_ed25519.pub           # copy <PUBLIC_KEY>
```

```bash
# vm-worker-p, wm-worker-k
mkdir -p ~/.ssh && chmod 700 ~/.ssh
echo "<PUBLIC_KEY>" >> ~/.ssh/authorized_keys   # set <PUBLIC_KEY> from master
chmod 600 ~/.ssh/authorized_keys
```

```bash
# vm-master, vm-worker-p, vm-worker-k
echo '<USER> ALL=(ALL) NOPASSWD: ALL' | sudo tee /etc/sudoers.d/evaluation    # set <USER> as current user
```

### Configuration

```bash
# vm-master
cp evaluation/eval.env.example evaluation/eval.env
vim evaluation/eval.env    # set IPs and SSH targets
```

### Run

#### Process-native

```bash
# vm-master
evaluation/process-native/s1-idle.sh
evaluation/process-native/s2-deployment.sh
evaluation/process-native/s3-scale-up.sh
evaluation/process-native/s4-scale-down.sh
evaluation/process-native/s5-crash-recovery.sh
evaluation/process-native/s6-rolling-update.sh
```

#### k3s

```bash
# vm-master
evaluation/k3s/s1-idle.sh
evaluation/k3s/s2-deployment.sh
evaluation/k3s/s3-scale-up.sh
evaluation/k3s/s4-scale-down.sh
evaluation/k3s/s5-crash-recovery.sh
evaluation/k3s/s6-rolling-update.sh
```

### Results

Are located in `evaluation/results/<setup>/<scenario>-<YYYYmmdd-HHMMSS>.csv`

| Column | Description |
|---|---|
| `run` | number of runs |
| `latency_ms` | time difference |
| `window_s` | idle window length |
| `requests`, `failed_requests` | S6 probe requests, non-200 responses |
| `downtime_ms` | S6 time from the first failed probe to the next successful one |
| `*_cpu_ms` | CPU time (user + system) during the window, summed over the measured processes |
| `*_cpu_pct` | `cpu_ms` divided by window length times 100 (100 = one core) |
| `*_rss_avg_kb`, `*_rss_max_kb` | RSS, summed over processes, mean and peak of all samples |
| `*_pss_avg_kb`, `*_pss_max_kb` | PSS, same |