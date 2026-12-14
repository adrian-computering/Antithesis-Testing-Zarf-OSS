# Built with the Zarf repository root as context.
FROM golang:1-trixie AS build
RUN apt-get update && apt-get install -y --no-install-recommends gcc libc6-dev && rm -rf /var/lib/apt/lists/*
RUN go install github.com/antithesishq/antithesis-sdk-go/tools/antithesis-go-toolexec@v0.9.0
WORKDIR /src
COPY . .
ENV CGO_ENABLED=1 ANTITHESIS_INSTRUMENT=github.com/zarf-dev/zarf
RUN --mount=type=cache,id=zarf-antithesis-gocache,target=/root/.cache/go-build \
    go build -mod=vendor -toolexec=antithesis-go-toolexec -o /out/driver ./antithesis/zarf-oci/driver \
 && test "$(go tool nm /out/driver | grep -c 'voidstarHandler).init_coverage')" -gt 0

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl jq procps && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/driver /usr/local/bin/driver
COPY --from=build /symbols /symbols
COPY antithesis/zarf-oci/driver/first_start_workload antithesis/zarf-oci/driver/serial_driver_wait /opt/antithesis/test/v1/main/
RUN chmod 755 /opt/antithesis/test/v1/main/*
ENV WORK_DIR=/work
CMD ["/usr/local/bin/driver"]
