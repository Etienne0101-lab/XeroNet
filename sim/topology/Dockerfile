# NGP-FI sim image: minimal container running the real ngpfi binary.
# Build context is the repo root; the Dockerfile lives in sim/topology/
# so `docker compose -f sim/topology/<topology>.yml up` works from root.
# The Go toolchain is vendored (go.mod + vendor/), so no module downloads
# are needed at image build time.
FROM golang:1.23-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY vendor ./vendor
COPY cli ./cli
COPY config ./config
RUN go build -mod=vendor -trimpath -o /ngpfi ./cli/cmd/ngpfi

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates iproute2 iputils-ping \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /ngpfi /usr/local/bin/ngpfi
ENTRYPOINT ["ngpfi"]
