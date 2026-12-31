# 注入 Playbook（inject_playbooks.yaml）

`inject_playbooks.yaml` 是一个**注入用示例 playbook（模板）**，默认是空操作，
用于在不改动内置 playbook 与 role 代码的前提下，在默认参数加载完成后覆盖 / 修改参数。
KubeKey 不内置该文件，需要你在自己的项目（或本地 playbook 目录）中创建。

创建后，通过
[`playbooks` 注入机制](../../framework/002-playbook.md#注入自定义-playbookinject-playbooks) 引用：

```yaml
spec:
  playbooks:
    - order: 1.5                        # 插在第 1、2 个原始 play 之间
      path: hook/inject_playbooks.yaml # 在本地项目中创建的注入 playbook（相对项目根）
```

## 架构图

```mermaid
flowchart LR
  subgraph ORIG["原始 playbook（内置）"]
    direction LR
    P1["Play 1<br/>native/root"]
    P2["Play 2<br/>hook/pre_install.yaml"]
    P3["Play 3<br/>defaults/cli → precheck"]
  end
  INJ["注入 playbook<br/>order: 1.5<br/>inject_playbooks.yaml"]
  subgraph ACT["可用动作"]
    direction LR
    A1["set_fact<br/>单主机变量"]
    A2["add_hostvars<br/>多主机变量"]
    A3["debug<br/>打印变量"]
  end
  P1 --> INJ --> P2 --> P3
  INJ -.-> ACT
```

![architecture](../../../images/architecture.png)

## Playbook 与 Role 功能

### Play 编排

| 顺序 | 目标主机 | Roles / 动作 | 功能与触发条件 |
|---|---|---|---|
| 1 | all | `set_fact` | 针对当前 play 主机覆盖运行时变量（如 `.kubernetes.version`） |
| 2 | 指定 hosts | `add_hostvars` | 批量给多台主机写入/覆盖变量 |
| 3 | all | `debug` | 打印变量值，验证注入是否生效 |

### Role 职责

| Role | 功能 |
|---|---|
| 注入点 | 通过 `spec.playbooks[].order` 定位；`order: 1.5` 表示插在第 1、2 个原始 play 之间 |
| 作用范围 | 仅在本次 playbook 运行期间有效，不写回 config 文件；持久化定制应写在 config spec 中 |

## 你能做什么

- 用 `set_fact` 覆盖当前主机的运行时变量（针对单个 host play）。
- 用 `add_hostvars` 批量给多台主机写入 / 覆盖变量（类似 `set_fact` 但作用于多主机）。
- 用 `debug` 打印变量，方便排查注入是否正确生效。

## 完整示例

文件内容默认全部以注释形式给出，取消对应注释即可生效：

```yaml
- name: Inject | Inject and override playbook variables
  hosts:
    - all
  tasks:
    # 示例 1：覆盖单一变量（针对当前 play 的所有主机生效）
    # - name: Inject | Override a single variable via set_fact
    #   set_fact:
    #     .kubernetes.version: "v1.31.0"

    # 示例 2：按分组 / 主机条件覆盖变量
    # - name: Inject | Override variables for a specific group
    #   set_fact:
    #     .kubernetes.container_manager: "containerd"
    #   when:
    #     - .groups.k8s_cluster | default list | has .inventory_hostname

    # 示例 3：批量给多台主机注入变量（add_hostvars）
    # - name: Inject | Add host variables to multiple hosts
    #   add_hostvars:
    #     hosts: ["all"]
    #     vars:
    #       custom_label: "injected-by-hook"

    # 示例 4：调试 —— 确认注入前的变量取值
    # - name: Inject | Debug current variables
    #   debug:
    #     msg: "kubernetes version is {{ .kubernetes.version }}"
```

## 注意事项

- 注入的变量仅在「当前 playbook 运行期间」有效（运行时变量），不会写回你的 config 文件。
  如需持久化定制，应当优先在 config 的 spec 中声明。
- 仅当确有「默认参数加载后仍需二次计算 / 条件覆盖」的需求时才启用示例。
- 请在自己的项目（或本地 playbook 目录）中创建该文件，并用相对路径引用；KubeKey 内置包不再提供此文件。
- 关于 `order` 定位、排序规则、空路径跳过等行为，详见
  [注入自定义 Playbook](../../framework/002-playbook.md#注入自定义-playbookinject-playbooks)。
