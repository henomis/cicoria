# A cicoria server with Claude Code. Build it from the top of the repository:
#
#   docker build -f examples/container/Dockerfile -t cicoria .
#
# The home directory holds the projects, the login of the agent and what cicoria
# remembers: keep it on a volume. Nothing secret is in the image.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY internal internal
RUN CGO_ENABLED=0 go build -trimpath -o /cicoria .

FROM node:24-trixie-slim
# tini passes SIGTERM on to cicoria, and reaps what the agents leave behind.
RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates git openssh-client tini \
	&& rm -rf /var/lib/apt/lists/* \
	&& npm install -g @anthropic-ai/claude-code \
	&& npm cache clean --force
COPY --from=build /cicoria /usr/local/bin/cicoria
# The user of the image cannot write where Claude Code is: build again to update it.
ENV HOME=/home/node DISABLE_AUTOUPDATER=1
USER node
# "cicoria server connect" run in the container is on this directory too.
WORKDIR /home/node
ENTRYPOINT ["tini", "--", "cicoria", "server"]
