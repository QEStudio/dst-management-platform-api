#!/bin/bash
# 游戏更新：与安装共用专用仓库 dst-no-privileges-install-script 的无特权脚本
# （幂等：重复执行会跳过已装部分，并经 SteamCMD validate/更新 DST 本体），
# 不走上游 apt/dpkg 路线；优先工作目录下的专用仓库 checkout，
# 缺失时用面板内置副本（.no-privileges/，启动时释放）。
# macOS 不适用无特权脚本（Debian 专用），保留原 SteamCMD 更新方式。

set -e

WORK_DIR=$(pwd)
STEAM_DIR="$WORK_DIR/steamcmd"
DST_DIR="$WORK_DIR/dst"

function error_exit() {
    echo -e "==>dmp@@ 更新失败 @@dmp<=="
    exit 1
}

trap error_exit ERR

if [ "$(uname -s)" != "Linux" ]; then
    cd "${STEAM_DIR}" || error_exit
    ./steamcmd.sh +login anonymous +force_install_dir "${DST_DIR}" +app_update 343050 validate +quit || error_exit
    echo -e "==>dmp@@ 更新完成 @@dmp<=="
    exit 0
fi

if [ -f "$WORK_DIR/dst-no-privileges-install-script/install.sh" ]; then
    bash "$WORK_DIR/dst-no-privileges-install-script/install.sh"
else
    bash "$WORK_DIR/.no-privileges/install.sh"
fi

echo -e "==>dmp@@ 更新完成 @@dmp<=="
