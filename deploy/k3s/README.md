# 自动部署到单节点 K3s

GitHub Actions 在 `main` 上测试前端和 Go API，并构建两个 `linux/amd64` 镜像。API 和 worker 共用后端镜像。首次部署默认通过 SSH 直传镜像；已有部署可以启用私有腾讯云镜像仓库 TCR，让 K3s 按摘要拉取镜像，后续发布复用仓库和节点中的镜像层。

## 首次配置

1. 准备 x86_64 Linux 服务器、就绪的 K3s 节点、`local-path` 存储类和可从部署运行器访问的 SSH 端口。Ubuntu 需有 `python3-yaml`。首次启动时节点需要能拉取 MySQL、Redis 和 RabbitMQ 基础镜像。
2. 生成一对专用于 GCFeed 的 Ed25519 密钥。在仓库设置中创建仅允许 `main` 分支的 GitHub Environment `production`。在这个环境中填写：

   | 类型 | 名称 | 内容 |
   | --- | --- | --- |
   | Secret | `GCFEED_DEPLOY_KEY` | 专用部署私钥 |
   | Secret | `GCFEED_KNOWN_HOSTS` | 已通过云控制台指纹核对的 SSH known_hosts 行 |
   | Variable | `GCFEED_DEPLOY_HOST` | SSH 主机名或公网地址 |
   | Variable | `GCFEED_DEPLOY_PORT` | 默认 22 |
   | Variable | `GCFEED_DEPLOY_USER` | 默认 root，对应下面的受限 SSH 公钥 |

3. 将该提交的源码放到云主机，在仓库根目录运行：

   ```bash
   sudo bash deploy/k3s/install.sh 'ssh-ed25519 替换为专用公钥 gcfeed-actions-deploy'
   ```

   安装器会创建 `gcfeed` 命名空间和随机生成的应用凭据，并将受限接收程序安装到 `/opt/gcfeed-deploy`。专用 SSH 密钥接受 `deploy <完整提交号>` 和镜像数据流，或 `deploy-tcr <完整提交号> <API 摘要> <Web 摘要>`。安装器可以重复运行。此配置适用于新安装的 GCFeed；若已有来源不同的同名资源，先检查其配置。

4. 在 GitHub 的 **Actions** 页面选择部署工作流，在 `main` 上运行一次。后续推送到 `main` 会自动触发。首次接收完成后启动六个 Deployment，后续更新依次切换 API、worker 和 Web。发布通过 Web Service 访问 Feed，检查返回的 `scene` 和 `items`。部署中断会在下一次更新时尝试恢复，单副本更新期间可能短暂中断。

## 已有部署启用私有 TCR

1. 在 TCR 个人版准备 `ccr.ccs.tencentyun.com/slyslyan-gcfeed/gcfeed-api` 和 `ccr.ccs.tencentyun.com/slyslyan-gcfeed/gcfeed-web` 两个私有仓库。在 GitHub 的 `production` 环境中添加 `TCR_PUSH_USER` 和 `TCR_PUSH_PASSWORD`，凭据须能推送和读取这两个仓库。
2. 确认 GCFeed 已完成首次部署，按上文重新运行当前版本的安装器。使用能读取这两个仓库的 Docker 配置创建集群 Secret。Docker 配置应包含 `ccr.ccs.tencentyun.com` 的 `auths` 条目，并保存在权限受限的文件中。

   ```bash
   sudo k3s kubectl -n gcfeed create secret generic gcfeed-tcr-pull \
     --type=kubernetes.io/dockerconfigjson \
     --from-file=.dockerconfigjson=/root/tcr-docker-config.json --dry-run=client -o yaml \
     | sudo k3s kubectl apply --server-side --field-manager=gcfeed-registry -f -
   ```

3. 在 `production` 环境设置变量 `GCFEED_RELEASE_TRANSPORT=tcr`，随后推送 `main` 或手动运行部署工作流。首次上传需要推送完整镜像。之后工作流通过 SSH 发送提交号和镜像摘要，节点先拉取并验证两个镜像，再切换应用并检查 Feed。K3s 的部署镜像引用应包含 `@sha256:`。需要恢复 SSH 直传时，删除该变量，再运行一次 `main` 的部署工作流。

## 验收和访问

```bash
sudo k3s kubectl -n gcfeed get pods,pvc
sudo k3s kubectl -n gcfeed get deployments api worker web \
  -o 'custom-columns=SERVICE:.metadata.name,IMAGE:.spec.template.spec.containers[0].image'
```

没有域名时，在自己电脑上通过 SSH 隧道打开 `http://localhost:18080`：

```bash
ssh -t -L 18080:127.0.0.1:18080 ubuntu@服务器地址 \
  'sudo k3s kubectl -n gcfeed port-forward --address 127.0.0.1 service/web 18080:80'
```

对外提供 HTTPS 时，将域名解析到主机，在 `gcfeed` 内创建 `gcfeed-tls` TLS Secret，替换 [Ingress 示例](ingress.example.yaml) 中的域名后应用。Secure 刷新 Cookie 依赖 HTTPS。新实例可以上传一段样片检查播放和拖动进度；未提供推荐模型时，推荐首屏回退到最新流。

手动回退到仍保存在节点的镜像时，在服务器执行 `sudo python3 /opt/gcfeed-deploy/update.py 完整旧提交号`。回退到 TCR 中保留的镜像时，在命令末尾加上 `--tcr API摘要 Web摘要`。应用回滚不撤销数据库结构变更。更新安装器、接收程序或集群清单时，应使用新版本重新运行安装器并核对清单；日常代码发布自动更新应用镜像。
