FROM scratch
ARG TARGETARCH
COPY ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY ${TARGETARCH}/controller /controller
USER 65532:65532
ENTRYPOINT ["/controller"]
