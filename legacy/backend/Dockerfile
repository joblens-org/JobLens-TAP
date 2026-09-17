ARG BASE_IMAGE=almalinux:9.8

FROM ${BASE_IMAGE} AS runtime

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    HOST=0.0.0.0 \
    PORT=8000 \
    DB_PATH=/data/joblens.db \
    PACKAGE_DIR=/app/backend \
    CLUSTER_MAPPINGS_FILE=/app/backend/cluster_mappings.example.yaml

WORKDIR /app

RUN rm -f /etc/yum.repos.d/almalinux-*repo
COPY legacy/backend/container-repos/alma.repo /etc/yum.repos.d/almalinux.repo
COPY legacy/backend/container-repos/epel.repo /etc/yum.repos.d/epel.repo

RUN dnf -y update && \
    dnf install -y --allowerasing \
        bash \
        procps-ng \
        python3.12 \
        python3.12-pip \
        which && \
    dnf clean all && \
    rm -rf /var/cache/dnf

RUN alternatives --install /usr/bin/python python /usr/bin/python3.12 1 && \
    alternatives --set python /usr/bin/python3.12 && \
    alternatives --install /usr/bin/python3 python3 /usr/bin/python3.12 1 && \
    alternatives --set python3 /usr/bin/python3.12

COPY legacy/backend/requirements.txt ./backend/requirements.txt
RUN pip3.12 install --no-cache-dir -r backend/requirements.txt

COPY legacy/backend/ ./backend/

RUN mkdir -p /data

EXPOSE 8000

# --no-access-log：uvicorn 默认访问日志会打印含 token 的原始路径，绕过中间件脱敏；
# 请求日志已由 RequestLoggingMiddleware 统一输出（含 token 脱敏），此处关闭以免泄漏。
CMD ["python3.12", "-m", "uvicorn", "backend.app.main:app", "--host", "0.0.0.0", "--port", "8000", "--no-access-log"]
