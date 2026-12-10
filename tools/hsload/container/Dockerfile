# The Go server alone, as on familyclaw (Ubuntu 24.04 with tzdata); hsload mounts the binary at /opt/hsload.
FROM ubuntu:24.04
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends \
	tzdata ca-certificates >/dev/null && apt-get clean && rm -rf /var/lib/apt/lists/*
