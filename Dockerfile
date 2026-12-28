# Optional source build: docker build -t quarkmount-local:0.12.0 .
FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY src/go.mod src/go.sum ./
RUN go mod download
COPY src/ ./
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/quarkmount .

FROM scratch
COPY --from=build /out/quarkmount /quarkmount
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY licenses/ /licenses/
ENTRYPOINT ["/quarkmount"]
CMD ["serve"]
