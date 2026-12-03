# node-readiness-provider

[English](README.md) | 日本語

Kubernetes 向けの宣言的な **Node readiness シグナル**。`NodeReadinessCheck`
で「ノード上で満たされているべき条件」(CSI ドライバが kubelet に登録済み、
DaemonSet の Pod が Ready)を宣言すると、このコントローラがその評価結果を
`node.status.conditions` に書き込みます。その condition を Kubernetes の
[node-readiness-controller](https://github.com/kubernetes-sigs/node-readiness-controller)
(KEP-5233)のような taint 管理コントローラが読んでスケジューリングを
ゲートします。NRC がないクラスタでは、`removeTaint` でこのコントローラ自身に
startup taint を外させることもできます。

![Node Ready はワークロード ready ではない: ゲート導入前後のレース](docs/images/concept-race.svg)

## なぜ必要か

ノードがクラスタに参加すると、kubelet はコンテナランタイムとネットワークが
動いた時点で `Ready` を立てます。ワークロードが必要とする CSI ドライバ・
監視エージェント・セキュリティデーモンの準備は待たないため、それらがまだ
起動中の時間帯にスケジューラがノードへ Pod を詰め込みます。

`Ready` がカバーしないノードローカルな依存があるワークロードは、すべて
この問題に当たります:

- **CSI ボリュームマウント** — ドライバ(EBS、EFS、secrets-store など)が
  kubelet に登録される前に Pod が着地し、`FailedMount` で失敗します。
  オートスケーラ(Karpenter、Cluster Autoscaler)のスケールアウトでは
  新ノードのたびに発生します。
- **セキュリティ / 監視エージェント** — エージェント DaemonSet が Ready に
  なる前にアプリケーション Pod が起動・実行され、監査も可観測性も効かない
  時間帯が生まれます。
- **ノードローカルネットワーク** — アプリのトラフィックが流れる前に応答
  できている必要がある DNS キャッシュ、サービスメッシュのノードエージェント、
  CNI アドオン。
- **デバイスの前提** — GPU などの device-plugin DaemonSet がリソースを
  広告する前に、それを消費する Pod が到着するケース。

このレースの両パターンを、上流の Secrets Store CSI ドライバと起動に20秒
かかるノードエージェントを使って kind 上で再現し、このコントローラが
依存の準備完了まで startup taint を保持する構成で再実行しました
(`hack/demo/ab/`、実タイムスタンプ。以下のリプレイは記録した
`kubectl get -w` の出力を再生しています):

![リプレイ: CSI レースの before / after](docs/images/ab-csi-replay.svg)

![リプレイ: エージェントレースの before / after](docs/images/ab-ds-replay.svg)

| | before(ゲートなし) | after(startup taint + このコントローラ) |
| --- | --- | --- |
| 新ノードへの Pod バインド | ワークロード apply と同じ秒 | 依存が ready になったのと同じ秒 |
| `FailedMount` "driver … not found in the list of registered CSI drivers" | 10/10 Pod で 40–50 イベント | 0 |
| ノードエージェントが Ready になる前に実行されたアプリ Pod | 10/10、未監視 227 pod-秒 | 0/10、0 |

同じ実行の静的タイムライン: [CSI](docs/images/ab-csi-timeline.svg) ·
[node agent](docs/images/ab-ds-timeline.svg)。

定番の対策は *startup taint*(`--register-with-taints`、Karpenter の
`startupTaints`)を付けて「誰かが後で外す」ことです。今日その「誰か」は、
各 CSI ドライバ内の個別実装(EBS、EFS、FSx… それぞれにコピーとバグがある)
か、プラットフォームチームが自作するコントローラです。
node-readiness-controller は condition を消費しますが、この2種類のシグナルの
供給源は同梱していません。このプロジェクトがその供給源です。

## 全体像

![NodeReadinessCheck、このコントローラ、Node condition、node-readiness-controller、スケジューラの関係](docs/images/concept-architecture.svg)

両図の Mermaid ソース: [`docs/diagrams.md`](docs/diagrams.md)

## API

```yaml
apiVersion: readiness.node-readiness-provider.github.io/v1alpha1
kind: NodeReadinessCheck
metadata:
  name: secrets-store-csi-registered
spec:
  conditionType: readiness.node-readiness-provider.github.io/SecretsStoreCSIReady
  csiDriver:
    name: secrets-store.csi.k8s.io        # CSINode.spec.drivers に現れる名前
  nodeSelector:                           # 省略時は全ノード
    matchExpressions:
      - key: node-role.kubernetes.io/control-plane
        operator: DoesNotExist
  removeTaint:                            # 省略可。スタンドアロンモード
    key: readiness.node-readiness-provider.github.io/secrets-store-not-ready
    effect: NoSchedule
```

`csiDriver` と `daemonSet` はちょうど一方だけ指定します。

| チェック | 満たされる条件 | Node condition に書かれる reason |
| --- | --- | --- |
| `csiDriver.name` | そのノードの `CSINode.spec.drivers` にドライバが載っている | `CSIDriverRegistered`, `CSIDriverNotRegistered` |
| `daemonSet.{namespace,name}` | DaemonSet が所有する終了中でない Pod がそのノードで `Ready` | `DaemonSetPodReady`, `DaemonSetPodNotReady`, `DaemonSetPodNotFound`, `DaemonSetNotFound`, `DaemonSetNotTargetingNode` |

DaemonSet が対象にしていないノード(`nodeSelector` / 必須 node affinity が
一致しない)は、デフォルトでは reason `DaemonSetNotTargetingNode` で `True`
になります(GPU 専用エージェントが CPU ノードをブロックしないため)。この
デフォルトは DaemonSet 側の `nodeSelector` の書き間違いに対して fail-open
なので、チェックが選ぶ全ノードでエージェントが動くべき場合は
`daemonSet.onNodeNotTargeted: Unsatisfied` を設定してください。toleration は
意図的に考慮しません: startup taint を tolerate しない DaemonSet は、
condition で可視化すべき設定ミスだからです。

`conditionType` は所有する DNS サブドメインを接頭辞にした `prefix/Name`
形式が必須で、`*.kubernetes.io` / `*.k8s.io` 接頭辞は CRD バリデーションで
拒否されます。1つの condition type の論理的な所有者は1つだけです。複数の
`NodeReadinessCheck` が同じ type を宣言した場合、両方が `Accepted=False` に
なり、ノード側は reason `ConditionTypeConflict` で fail-closed になります。

ノードがチェックの `nodeSelector` から外れると、古い結果を残さずにその
チェックの condition をノードから削除します。コントローラは level-triggered
です: 再起動後は informer の初回リストで既存ノードが再キューされ、その時点の
`CSINode`・DaemonSet・Pod の状態から condition を再構築します。

### node-readiness-controller との組み合わせ

```yaml
apiVersion: readiness.node.x-k8s.io/v1alpha1
kind: NodeReadinessRule
metadata:
  name: secrets-store-csi
spec:
  conditions:
    - type: readiness.node-readiness-provider.github.io/SecretsStoreCSIReady
      requiredStatus: "True"
  taint:
    key: readiness.k8s.io/secrets-store-csi
    effect: NoSchedule
  enforcementMode: bootstrap-only
  nodeSelector:
    matchLabels: {}
```

この場合 `NodeReadinessCheck` の `removeTaint` は未設定にしてください。
taint の所有者は NRC です。

### スタンドアロンモード

`removeTaint` を設定すると、チェックが満たされた時点でコントローラがその
taint をノードから外します。パッチは現在の taint リストに対する `test`
操作付きの JSON パッチなので、並行する変更(たとえば初期化中に Karpenter が
startup taint を付け直した場合)があるとパッチは失敗し、最新状態で
reconcile がリトライされます。コントローラが taint を付け直すことは
ありません。

## 動作の仕組み

- **Node をキーにした reconciler** が1つ。`nodeSelector` が一致する全
  `NodeReadinessCheck` を評価し、`CSINode/<node>` とそのノード上の DaemonSet
  Pod を読み、結果の condition 群を **1回の** strategic-merge パッチで
  `nodes/status` に書き込みます。
- condition を書き直すのは status・reason・message が変わったときだけ。
  変化のない condition はデフォルトでは決して書き直しません:
  node-readiness-controller は `lastHeartbeatTime` を読まず、5,000 ノードで
  5分間隔のハートビートは毎秒約17回の `nodes/status` 書き込みに相当する
  ためです。stale な provider を検出する消費者がいる場合のみ
  `--heartbeat-period` を設定してください。これとは独立に
  `--resync-period`(デフォルト 10m)が informer キャッシュから全ノードを
  再評価します(変化時のみ書き込み)。
- `CSINode`、DaemonSet 所有の `Pod`(readiness/phase の変化のみ)、
  `DaemonSet`、`NodeReadinessCheck` の watch は、各チェックの
  `nodeSelector` に基づいて影響を受けるノードだけに伝播します。kubelet の
  Node status ハートビートはフィルタされます。
- Pod informer は DaemonSet コントローラが付ける `pod-template-generation`
  ラベル付きの Pod だけを list/watch し、identity・owner・`spec.nodeName`・
  phase・conditions のみ保持します。そのためコントローラのメモリは全 Pod
  ではなく DaemonSet Pod 数に比例します。ラベルのない DaemonSet Pod は
  不可視で、チェックは `False` のまま(fail-closed)です。
- 2つ目の reconciler が `NodeReadinessCheck.status`(`matchingNodes`、
  `satisfiedNodes`、`unsatisfiedNodes`、`Accepted` condition)を維持します。
- `--node-workers`(デフォルト 4)が並行 Node reconcile 数、すなわち並行
  `nodes/status` 書き込み数の上限です。API の 409/429 は workqueue が
  バックオフ付きでリトライします(故障注入テストでカバー)。

### メトリクス

controller-runtime のメトリクスと同じ `--metrics-bind-address` で提供され、
接頭辞は `node_readiness_provider_` です:

| メトリクス | ラベル | 意味 |
| --- | --- | --- |
| `node_condition_writes_total` | `condition_type`, `cause` | 書き込んだ condition(`created`, `transition`, `detail`, `heartbeat`, `removed`) |
| `node_condition_skips_total` | `condition_type` | Node に一致したが書き込み不要だった評価 |
| `node_status_patches_total` | `result` | `success`, `conflict`, `too_many_requests`, `error` |
| `taint_removals_total` | `result` | スタンドアロンモードの taint 削除: `success`, `stale`, `error` |
| `check_nodes` | `check`, `condition_type`, `state` | チェックごとの選択ノード数 `satisfied` / `unsatisfied` |
| `check_accepted` | `check`, `condition_type` | チェックが Accepted のとき 1 |

健全な定常状態では `node_condition_skips_total` が増え続け、
`node_condition_writes_total` は横ばいになります。

```
$ kubectl get nrcheck
NAME                            CONDITION                                                NODES   SATISFIED   AGE
secrets-store-csi-registered    readiness.node-readiness-provider.github.io/SecretsStoreCSIReady    12      12          3h
```

## ステータス

初期段階(v1alpha1)です。Kubernetes 1.37 の envtest、kind、および KWOK 上の
仮想 5,000 ノードでテスト済み。ベンチマーク・テスト計画・結果は
[`docs/scale-testing.md`](docs/scale-testing.md) に記載しています。
未対応: Helm チャート、カスタムメトリクス、API スロットリング注入、
アップグレードテスト。

## はじめる

### インストール

リリース済みバンドル(CRD、RBAC、Deployment。イメージは
`ghcr.io/node-readiness-provider/node-readiness-provider`)を適用します:

```sh
kubectl apply -f https://raw.githubusercontent.com/node-readiness-provider/node-readiness-provider/main/dist/install.yaml
```

次に `NodeReadinessCheck` を作成します。サンプルは両方のチェック種別を
カバーしています:

```sh
kubectl apply -k config/samples/
```

RBAC の補足: デフォルトのバンドルは、スタンドアロンの `removeTaint` 機能の
ために node(spec)への `patch` を付与します。taint を
node-readiness-controller が管理する(あるいは誰も管理しない)場合は、
`config/rbac/kustomization.yaml` の `taint_removal_role*.yaml` をコメント
アウトすれば、このコントローラの書き込み権限は `nodes/status` だけに
なります。

### ソースからインストール

```sh
make docker-build docker-push IMG=<your-registry>/node-readiness-provider:tag
make install                                                  # CRD
make deploy IMG=<your-registry>/node-readiness-provider:tag   # マネージャ
```

### アンインストール

```sh
kubectl delete -k config/samples/   # 先に CR を削除し、finalizer に condition を掃除させる
kubectl delete -f https://raw.githubusercontent.com/node-readiness-provider/node-readiness-provider/main/dist/install.yaml
```

(ソースからのインストールは `make undeploy` / `make uninstall`)。

## リリース(メンテナ向け)

`v*` タグを push すると release workflow が走ります: multi-arch イメージを
`ghcr.io/node-readiness-provider/node-readiness-provider:<tag>` に push し、
対応する `dist/install.yaml` を GitHub Release に添付します。`main` の
`dist/install.yaml` は
`make build-installer IMG=ghcr.io/node-readiness-provider/node-readiness-provider:<tag>`
で再生成します。

## コントリビュート

[CONTRIBUTING.md](CONTRIBUTING.md) を参照してください。`make help` で全ビルド
ターゲットを一覧できます。

## ライセンス

Copyright 2026 ikumiksn193.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
