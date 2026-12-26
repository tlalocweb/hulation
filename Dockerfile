FROM --platform=$BUILDPLATFORM tonistiigi/xx@sha256:40fe21f44bb8cddf1eb1226db190d0a984118f62ee02a91b77d99448d28264a6 AS xx
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS build
LABEL org.opencontainers.image.source=https://github.com/tlalocweb/hulation
LABEL org.opencontainers.image.description="Hula - the modern web server for DM and CDP services"
LABEL org.opencontainers.image.licenses=Apache-2.0

# get xx tools to build image
RUN apk add clang lld
COPY --from=xx / /

ADD hulation /src/hulation
ADD clickhouse /src/clickhouse
RUN mkdir -p /src
ARG TARGETPLATFORM
RUN xx-apk add musl-dev gcc
ENV CGO_ENABLED=1
WORKDIR /src/hulation
# RUN gcc -dumpmachine
ARG hulaversion=notset
ENV hulaversion=${hulaversion}
ARG hulabuilddate=notset
ENV hulabuilddate=${hulabuilddate}
RUN xx-go --wrap
RUN go build -ldflags "-X github.com/tlalocweb/hulation/config.Version=${hulaversion} -X github.com/tlalocweb/hulation/config.BuildDate=${hulabuilddate}" -o hula . && xx-verify hula
RUN go build -ldflags "-X github.com/tlalocweb/hulation/config.Version=${hulaversion} -X github.com/tlalocweb/hulation/config.BuildDate=${hulabuilddate}" -o hulactl ./model/tools/hulactl && xx-verify hulactl
#RUN go build -tags fiberhandlerdebug   -tags model_debug -ldflags "-X config.Version=$(hulaversion)" -o hula . && xx-verify hula
WORKDIR /src
#RUN git clone https://github.com/FiloSottile/mkcert.git
#WORKDIR /src/mkcert
#RUN go build -ldflags "-X main.Version=$(git describe --tags)" && xx-verify mkcert
FROM alpine:3.24.4@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN apk add --no-cache git ca-certificates
RUN mkdir -p /etc/hula /var/hula /hula /var/hula/public /var/hula/scripts /var/hula/sitedeploy
ADD hulation/docker-example-config.yaml /etc/hula/config.yaml
COPY --from=build /src/hulation/hula /hula/hula
COPY --from=build /src/hulation/hulactl /hula/hulactl
COPY --from=build /src/hulation/scripts /hula/scripts
# could place a copy in /var/hula/scripts in case someone wants to edit them, etc.
# config would need to updated
# COPY --from=build /src/hulation/hula/scripts /var/hula/scripts
#COPY --from=build /src/mkcert/mkcert /usr/bin
ENTRYPOINT [ "/hula/hula", "-config", "/etc/hula/config.yaml" ]
