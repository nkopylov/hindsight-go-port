# familyclaw copy for the P6.17a drill: Ubuntu 24.04 with a real systemd, user openclaw, the production
# hindsight.service, and the Python 1.3.0 venv from the production freeze (system Python 3.12.3, pip, --no-deps).
# pg0 unpacks PostgreSQL 18.7 into ~openclaw/.pg0 at the first start, as on the server. drill.sh enables the unit
# once the env file and the family copy are in place.
FROM ubuntu:24.04
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends \
	systemd systemd-sysv dbus curl ca-certificates procps iproute2 python3 python3-venv jq >/dev/null \
	&& apt-get clean && rm -rf /var/lib/apt/lists/*
RUN useradd -m -s /bin/bash openclaw
COPY requirements-prod.txt /tmp/requirements-prod.txt
RUN python3 -m venv /home/openclaw/.hindsight-server/venv \
	&& /home/openclaw/.hindsight-server/venv/bin/pip install -q --no-cache-dir --no-deps -r /tmp/requirements-prod.txt \
	&& /home/openclaw/.hindsight-server/venv/bin/pip install -q --no-cache-dir --no-deps --only-binary :all: hindsight-api-slim==1.3.0 \
	&& rm /tmp/requirements-prod.txt
COPY hindsight.service /etc/systemd/system/hindsight.service
RUN chown -R openclaw:openclaw /home/openclaw
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
