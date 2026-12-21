# Hindsight (Python) from PyPI, unpatched, on the base image upstream's own Dockerfile uses.
FROM python:3.11-slim@sha256:d53230baf257e695b3d3096b8bfe47bb24ebde171eb74b9d3c5164cf017849cf
COPY requirements.txt /tmp/requirements.txt
RUN python -m venv --without-pip /venv \
	&& pip --python /venv/bin/python install --no-cache-dir --no-deps --compile --only-binary :all: -r /tmp/requirements.txt \
	&& useradd -m hindsight
USER hindsight
ENV PYTHONUNBUFFERED=1 PATH=/venv/bin:$PATH
WORKDIR /home/hindsight
EXPOSE 8888
ENTRYPOINT ["hindsight-api"]
