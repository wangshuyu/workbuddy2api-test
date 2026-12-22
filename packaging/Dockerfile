FROM scratch
COPY --chown=65532:65532 LICENSE /data/runtime/LICENSE
ARG TARGETARCH
COPY --chmod=755 wblite-${TARGETARCH} /wblite
COPY ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
ENV DATA_DIR=/data/runtime TMPDIR=/data/runtime LISTEN=0.0.0.0:7864
USER 65532:65532
EXPOSE 7864
ENTRYPOINT ["/wblite"]
