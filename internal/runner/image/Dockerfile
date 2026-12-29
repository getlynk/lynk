# One GitHub job on Linux, close to GitHub's own ubuntu-latest: Ubuntu 24.04, Docker, Node and the usual tools. Workflows bring other versions and languages with setup-node, setup-go and so on.
FROM node:24-bookworm-slim AS node
FROM docker/compose-bin:latest AS compose
FROM ghcr.io/actions/actions-runner:latest
USER root
RUN apt-get update && apt-get install -y --no-install-recommends build-essential ca-certificates curl file gh git iptables jq openssh-client pkg-config python3 python3-venv rsync unzip wget xz-utils zip zstd \
  && rm -rf /var/lib/apt/lists/* && mkdir -p /opt/hostedtoolcache && chown runner:runner /opt/hostedtoolcache
COPY --from=node /usr/local/bin/node /usr/local/bin/
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
COPY --from=compose /docker-compose /usr/local/lib/docker/cli-plugins/docker-compose
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm && ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx && ln -s ../lib/node_modules/corepack/dist/corepack.js /usr/local/bin/corepack
ENV AGENT_TOOLSDIRECTORY=/opt/hostedtoolcache RUNNER_TOOL_CACHE=/opt/hostedtoolcache ACTIONS_RUNNER_PRINT_LOG_TO_STDOUT=0
COPY start.sh /lynk/start.sh
ENTRYPOINT ["bash", "/lynk/start.sh"]
