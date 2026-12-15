# familyclaw stand-in with a real systemd: user openclaw, the production hindsight.service and env file
# shape (stub server), pg0 tool stubs, and a test drop-in that runs a stub instead of the Go binary.
FROM ubuntu:24.04
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends \
	systemd systemd-sysv dbus curl python3 ca-certificates procps iproute2 >/dev/null && apt-get clean && rm -rf /var/lib/apt/lists/*
RUN useradd -m -s /bin/bash openclaw
COPY stub.py /opt/stub/stub.py
COPY pgstub.sh /opt/stub/pgstub.sh
COPY python.env /home/openclaw/.hindsight-server/env
COPY hindsight.service /etc/systemd/system/hindsight.service
RUN mkdir -p /home/openclaw/.hindsight-server/venv/bin /home/openclaw/.pg0/installation/18.7.0/bin \
	/etc/systemd/system/hindsight-go.service.d \
	&& printf '#!/bin/sh\nexec python3 /opt/stub/stub.py python\n' >/home/openclaw/.hindsight-server/venv/bin/hindsight-api \
	&& chmod 0755 /home/openclaw/.hindsight-server/venv/bin/hindsight-api /opt/stub/pgstub.sh \
	&& for t in pg_dump pg_restore psql; do ln -s /opt/stub/pgstub.sh /home/openclaw/.pg0/installation/18.7.0/bin/$t; done \
	&& printf '[Service]\nExecStart=\nExecStart=/usr/bin/python3 /opt/stub/stub.py go\n' >/etc/systemd/system/hindsight-go.service.d/stub.conf \
	&& chmod 0600 /home/openclaw/.hindsight-server/env && chown -R openclaw:openclaw /home/openclaw \
	&& systemctl enable hindsight.service
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
