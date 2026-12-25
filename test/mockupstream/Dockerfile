FROM docker.io/library/golang:1.27.3-trixie AS build
WORKDIR /src
COPY main.go certs.go recorder.go ./
RUN go mod init mockupstream && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /mockupstream .

FROM scratch
COPY --from=build /mockupstream /mockupstream
EXPOSE 443 9000
HEALTHCHECK --interval=1s --timeout=2s --start-period=1s --retries=15 CMD ["/mockupstream", "healthcheck"]
ENTRYPOINT ["/mockupstream"]
