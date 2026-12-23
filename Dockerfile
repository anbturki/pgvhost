FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
	CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/pgvhost ./cmd/pgvhost
RUN mkdir /out/certs

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build --chown=65532:65532 /out/certs /certs
COPY --from=build /out/pgvhost /pgvhost
COPY LICENSE NOTICE THIRD_PARTY_LICENSES /licenses/
USER 65532:65532
EXPOSE 5432 9090
HEALTHCHECK --interval=5s --timeout=4s --start-period=10s CMD ["/pgvhost", "healthcheck"]
ENTRYPOINT ["/pgvhost"]
CMD ["serve"]
