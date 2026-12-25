FROM node:24-trixie-slim@sha256:4d00acb4bcc42c454c4eb801526f7ad7f772ea3bd4fd168c5cc2e384abcbb9d4

RUN apt-get update \
    && apt-get install -y --no-install-recommends bubblewrap ca-certificates gh git openssh-client tini \
    && rm -rf /var/lib/apt/lists/*

RUN groupmod -n desklet node \
    && usermod -l desklet -d /home/desklet -m node

ARG TARGETPLATFORM
COPY $TARGETPLATFORM/desklet /usr/bin/desklet

USER desklet
WORKDIR /home/desklet
VOLUME ["/home/desklet"]

ENTRYPOINT ["tini", "--", "desklet"]
CMD ["host", "run"]
