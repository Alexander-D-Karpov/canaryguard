# Версия Playwright должна совпадать с версией образа.
FROM mcr.microsoft.com/playwright/python:v1.66.1-noble
RUN pip install --no-cache-dir --break-system-packages playwright==1.66.1
WORKDIR /app
COPY python/src/canaryguard ./canaryguard
COPY canaries/browser/canary.py ./
USER pwuser
ENV PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1
CMD ["python3", "canary.py"]
