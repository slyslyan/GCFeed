# GitHub 自动部署到 K3s

提交进入 `main` 后，GitHub Actions 运行 Go 测试、前端测试和生产构建。首次发布时先向 `gcfeed-k3s-api` 和 `gcfeed-k3s-web` 推送空的探测镜像，验证两个包都拒绝匿名读取后，才以完整 Git SHA 发布项目镜像。API 和 worker 共用后端镜像。两份镜像都成功且提交仍是当前 `main` 时，工作流更新 `gcfeed-k3s-web:production`。服务器每轮检查结束约三分钟后再检查新版本。GitHub 无需保存主机 SSH 私钥。

## 第一次上线

1. 在仓库 **Actions → Test and publish GCFeed** 确认首次发布成功。保持两个 GHCR 包为 **Private**。用有权读取这两个包的 GitHub 账户创建仅勾选 `read:packages` 的经典 PAT，并设置到期时间。[GHCR 认证文档](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry)
2. 登录 x86_64 的 K3s 服务器，确认节点 `Ready`，可用存储类为 `local-path`。在 Ubuntu 上安装 `python3-yaml`。下载已发布提交的本仓库源码，进入源码目录，在服务器上执行：

   ```bash
   sudo bash deploy/k3s/install.sh
   ```

   首次运行会提示输入 GitHub 用户名和只读 PAT。凭据仅保存为 Kubernetes Secret `gcfeed/ghcr-pull`，主机检查版本和 K3s 拉取镜像均使用这一份凭据。数据库、队列、缓存及应用的凭据由脚本在服务器生成。持久卷保存在当前节点，配置适用于一套新的 `gcfeed` 实例。若命名空间中已有其他来源的工作负载或密钥，请先核对归属。
3. 安装器等待六个 Deployment 就绪，并经 Web Service 验证 Feed 返回有效 JSON 后启用定时器。查看状态：

   ```bash
   sudo k3s kubectl -n gcfeed get pods,pvc
   sudo systemctl list-timers gcfeed-update.timer
   sudo journalctl -u gcfeed-update.service -n 30 --no-pager
   ```

## 访问与发布

Web 默认使用 ClusterIP。在自己电脑上运行下面的命令，再用浏览器打开 `http://localhost:18080`：

```bash
ssh -t -L 18080:127.0.0.1:18080 ubuntu@服务器地址 \
  'sudo k3s kubectl -n gcfeed port-forward --address 127.0.0.1 service/web 18080:80'
```

要启用公网 HTTPS，将域名指向服务器，在 `gcfeed` 命名空间创建名为 `gcfeed-tls` 的 TLS Secret，将 [Ingress 示例](ingress.example.yaml) 中的域名改为自己的域名后应用。应用配置启用了 Secure 刷新 Cookie。首次上线后可上传样片并拖动进度条验证媒体读取。

日常应用发布由定时器逐个更新 API、worker、Web。Feed 验收失败会尝试恢复上一次的镜像。单副本更新可能短暂中断，应用镜像回退不会撤销数据库变更。K3s 清单、更新器或 systemd 配置改动需要用新源码重新执行安装脚本。镜像拉取令牌轮换使用 `sudo python3 deploy/k3s/registry-auth.py --rotate`。

如需保持特定版本，停止定时器，等待正在执行的更新结束，再执行：

```bash
sudo systemctl stop gcfeed-update.timer
sudo /usr/local/sbin/gcfeed-update <完整提交SHA>
```

要恢复跟随 `main`，执行 `sudo systemctl enable --now gcfeed-update.timer`。初装仅启动基础服务；推荐模型需要另行提供，缺少快照时推荐首屏回退到最新流。
