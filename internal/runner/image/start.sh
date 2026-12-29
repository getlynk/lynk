# Inside the container: a Docker of its own if the job may have one, then exactly one job.
set -euo pipefail
if [ -n "${OWN_DOCKER:-}" ]; then
  # Docker needs its own control group before it can limit the containers of a job (the same steps as Docker's own `dind`).
  if [ -f /sys/fs/cgroup/cgroup.controllers ]; then
    mkdir -p /sys/fs/cgroup/init
    xargs -rn1 < /sys/fs/cgroup/cgroup.procs > /sys/fs/cgroup/init/cgroup.procs 2>/dev/null || true
    sed 's/ / +/g; s/^/+/' /sys/fs/cgroup/cgroup.controllers > /sys/fs/cgroup/cgroup.subtree_control || true
  fi
  rm -f /var/run/docker.pid
  dockerd > /var/log/dockerd.log 2>&1 &
  for _ in $(seq 120); do docker info >/dev/null 2>&1 && break; sleep 0.5; done
  docker info >/dev/null 2>&1 || { echo "Docker did not start in the container"; tail -20 /var/log/dockerd.log; exit 1; }
  # Images are kept for the next job, nothing else is.
  docker ps -aq | xargs -r docker rm -fv >/dev/null
  docker volume prune -af >/dev/null; docker image prune -af --filter until=336h >/dev/null
fi
unset OWN_DOCKER
chown runner:runner /opt/hostedtoolcache 2>/dev/null || true
cd /home/runner
exec setpriv --reuid=runner --regid=runner --init-groups env HOME=/home/runner USER=runner ./run.sh
