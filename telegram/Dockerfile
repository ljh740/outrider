FROM scratch
COPY build/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY build/ask-human /ask-human
# ask-human 在容器内固定为接收器角色；docker exec /ask-human request|wait|health 直接运行镜像内的程序。
ENV ASK_HUMAN_ROLE=receiver
ENTRYPOINT ["/ask-human"]
CMD ["serve"]
