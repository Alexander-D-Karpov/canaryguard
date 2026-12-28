FROM python:3.14-alpine
WORKDIR /app
COPY python/src/canaryguard ./canaryguard
COPY canaries/hang/canary.py ./
USER nobody
ENV PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1
CMD ["python", "canary.py"]
