FROM python:3.14-alpine
WORKDIR /app
COPY shop/shop.py ./
USER nobody
ENV PYTHONUNBUFFERED=1 PORT=8000
EXPOSE 8000
HEALTHCHECK --interval=5s --timeout=3s --start-period=5s CMD wget -qO- http://127.0.0.1:8000/healthz || exit 1
CMD ["python", "shop.py"]
