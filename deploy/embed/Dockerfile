# papaya-embed: the Conductor's memory's small local model (server.py).
# The model is fetched at build time, so the running container needs no
# network: run it on the hub's private network only, with a memory cap
# (docker run --memory=600m ...).
FROM python:3.12-slim
RUN pip install --no-cache-dir fastembed==0.4.* && useradd -u 10002 -m embed && mkdir /models && chown embed /models
USER embed
RUN python -c "from fastembed import TextEmbedding; TextEmbedding('BAAI/bge-small-en-v1.5', cache_dir='/models')"
COPY server.py /app/server.py
ENV PORT=8099 EMBED_THREADS=2 HF_HUB_OFFLINE=1
EXPOSE 8099
CMD ["python", "/app/server.py"]
