FROM nousresearch/hermes-agent:v0.23.6@sha256:0baca7f8fc79c3cac0b06d3537e8d2e98b5ee1283f2d7d73a763d42cabfa579b
RUN python -m ensurepip && python -m pip install --no-cache-dir ddgs==9.16.1 PyYAML==6.0.3
RUN --mount=type=bind,source=patch_run_events.py,target=/tmp/patch_run_events.py python /tmp/patch_run_events.py
COPY --chmod=755 start.sh /usr/local/bin/sharp-hermes
COPY configure.py windows.py /opt/sharp/
ENTRYPOINT ["/usr/local/bin/sharp-hermes"]
