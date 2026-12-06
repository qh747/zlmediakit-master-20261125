# 验证判据（编译）

Diátaxis：**how-to**。

触发：合基线后的验证、本地确认 `MediaServer` 可产出。子模块换源说明只在本文件。

## 步骤

本轮标准是编译通过。在仓库根目录执行：

```sh
cmake -S . -B build -DCMAKE_BUILD_TYPE=Release
cmake --build build -j"$(nproc)"
```

前置条件是子模块已检出：

```sh
git submodule update --init --recursive
```

`.gitmodules` 指向 gitee，不可达时先换源：

```sh
cp .gitmodules_github .gitmodules && git submodule sync --recursive
```

## 完成标准

两条都要满足：`cmake --build` 退出码为 0，且产物 `MediaServer` 存在。

| `CMAKE_BUILD_TYPE` | 产物路径 |
| --- | --- |
| `Release` | `release/linux/Release/MediaServer` |
| `Debug` 或不设 | `release/linux/Debug/MediaServer` |

产物不在 `build/` 下，在仓库根的 `release/` 下。用脚本判定：

```sh
cmake --build build -j"$(nproc)" || exit 1
ls release/linux/*/MediaServer >/dev/null
```
