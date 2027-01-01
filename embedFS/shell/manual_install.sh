#!/bin/bash
# 游戏安装（Linux）：使用专用仓库 dst-no-privileges-install-script 的无特权安装脚本，
# 不走上游 apt/dpkg 安装路线（只读根文件系统容器里 dpkg 写不进 /var/lib/dpkg 会直接失败）。
# 该脚本只写工作目录（/home/container），不执行 apt/dpkg --add-architecture、不装系统包，
# 并可重复执行（已装部分跳过，DST 本体走 SteamCMD validate/更新）。
# 优先用工作目录下专用仓库的checkout，缺失时用面板内置的同一套副本（.no-privileges/，启动时释放）。

set -e

WORK_DIR=$(pwd)

if [ -f "$WORK_DIR/dst-no-privileges-install-script/install.sh" ]; then
    exec bash "$WORK_DIR/dst-no-privileges-install-script/install.sh"
fi

exec bash "$WORK_DIR/.no-privileges/install.sh"
