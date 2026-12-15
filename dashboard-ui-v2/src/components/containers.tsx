/**
 * Copyright 2024 Juicedata Inc
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

import { ProCard } from '@ant-design/pro-components'
import { Button, Space, Table, Tag, Tooltip } from 'antd'
import { ContainerStatus } from 'kubernetes-types/core/v1'
import { FormattedMessage } from 'react-intl'
import { useParams } from 'react-router-dom'

import { DebugModal } from '.'
import LogModal from './log-modal'
import StatsModal from './stats-modal'
import WarmupModal from './warmup-modal'
import XTermModal from './xterm-modal'
import UpgradeModal from '@/components/upgrade-modal.tsx'
import { useVersion } from '@/hooks/use-version.ts'
import {
  AccessLogIcon,
  DebugIcon,
  LogIcon,
  StatsIcon,
  TerminalIcon,
  UpgradeIcon,
  WarmupIcon,
} from '@/icons'
import { DetailParams } from '@/types'
import { Pod } from '@/types/k8s'
import {
  isCacheGroupWorkerPod,
  isMountContainer,
  isMountPod,
  supportBinarySmoothUpgrade,
  supportDebug,
} from '@/utils'

// rz/sz is only present where the image ships it: mount pods and injected jfs-mount
// sidecars, plus the csi node/controller juicefs-plugin container. The dashboard image
// is alpine based and has no lrzsz, so its own container keeps a plain terminal.
function supportFileTransfer(pod: Pod, container: ContainerStatus) {
  if (isMountContainer(container)) return true

  const app = pod.metadata?.labels?.app
  return (
    container.name === 'juicefs-plugin' &&
    (app === 'juicefs-csi-controller' || app === 'juicefs-csi-node')
  )
}

// Mirrors execAllowed in pkg/dashboard/pod.go, which enforces it: the terminal is only offered
// in containers that run the JuiceFS client or the CSI driver, and in juicefs-operator pods.
function supportExec(pod: Pod, container: ContainerStatus) {
  // init containers have exited unless they are restartable, which is how native sidecars run
  const init = pod.spec?.initContainers?.find((c) => c.name === container.name)
  if (init && init.restartPolicy !== 'Always') return false

  const labels = pod.metadata?.labels ?? {}
  if (labels['app.kubernetes.io/name'] === 'juicefs-mount') return true
  if (labels['app.kubernetes.io/managed-by'] === 'juicefs-operator') return true
  if (
    labels.app === 'juicefs-csi-node' ||
    labels.app === 'juicefs-csi-controller'
  )
    return true
  if (labels['done.sidecar.juicefs.com/inject'] !== 'true') return false
  if (/^jfs-mount(-\d+)?$/.test(container.name)) return true
  // the VCI serverless sidecar is named jfs-mount-<pvc name>
  return (
    pod.metadata?.annotations?.['vke.volcengine.com/burst-to-vci'] ===
      'enforce' && container.name.startsWith('jfs-mount-')
  )
}

const Containers: React.FC<{
  pod: Pod
  containerStatuses?: Array<ContainerStatus>
}> = (props) => {
  const { pod, containerStatuses } = props

  const { namespace, name } = useParams<DetailParams>()
  const { data: versionData } = useVersion()

  return (
    <ProCard title={<FormattedMessage id="containerList" />}>
      <Table
        columns={[
          {
            title: <FormattedMessage id="containerName" />,
            dataIndex: 'name',
          },
          {
            title: <FormattedMessage id="image" />,
            dataIndex: 'image',
            render: (image) => {
              return <div style={{ maxWidth: '400px' }}>{image}</div>
            },
          },
          {
            title: <FormattedMessage id="restartCount" />,
            dataIndex: 'restartCount',
          },
          {
            title: <FormattedMessage id="status" />,
            dataIndex: 'ready',
            render: (_, cn) => {
              const color = cn.ready ? 'green' : 'red'
              const text = cn.ready ? 'Ready' : 'NotReady'
              return <Tag color={color}>{text}</Tag>
            },
          },
          {
            title: <FormattedMessage id="startAt" />,
            dataIndex: ['state', 'running', 'startedAt'],
            key: 'startAt',
            render: (_, container) => {
              const startAt = container.state?.running?.startedAt || container.state?.terminated?.startedAt
              return startAt ? new Date(startAt).toLocaleString() : '-'
            },
          },
          {
            title: <FormattedMessage id="action" />,
            key: 'action',
            render: (record, c) => (
              <Space>
                <LogModal
                  namespace={namespace!}
                  name={name!}
                  container={record.name}
                  hasPrevious={c.restartCount > 0}
                >
                  {({ onClick }) => (
                    <Tooltip title="Log" zIndex={0}>
                      <Button
                        className="action-button"
                        onClick={onClick}
                        icon={<LogIcon />}
                      />
                    </Tooltip>
                  )}
                </LogModal>
                {supportExec(pod, record) ? (
                  <XTermModal
                    namespace={namespace!}
                    name={name!}
                    container={record.name}
                    enableFileTransfer={supportFileTransfer(pod, record)}
                  >
                    {({ onClick }) => (
                      <Tooltip title="Exec in container" zIndex={0}>
                        <Button
                          className="action-button"
                          icon={<TerminalIcon />}
                          onClick={onClick}
                        />
                      </Tooltip>
                    )}
                  </XTermModal>
                ) : null}
                {isMountPod(pod) ||
                isMountContainer(record) ||
                isCacheGroupWorkerPod(pod) ? (
                  <>
                    <LogModal
                      namespace={namespace!}
                      name={name!}
                      container={record.name}
                      hasPrevious={false}
                      type="accesslog"
                    >
                      {({ onClick }) => (
                        <Tooltip title="Access Log" zIndex={0}>
                          <Button
                            className="action-button"
                            onClick={onClick}
                            icon={<AccessLogIcon />}
                          />
                        </Tooltip>
                      )}
                    </LogModal>
                    {supportDebug(c.image) ? (
                      <DebugModal
                        namespace={namespace!}
                        name={name!}
                        container={record.name}
                      >
                        {({ onClick }) => (
                          <Tooltip title="Debug" zIndex={0}>
                            <Button
                              className="action-button"
                              onClick={onClick}
                              icon={<DebugIcon />}
                            />
                          </Tooltip>
                        )}
                      </DebugModal>
                    ) : null}

                    <WarmupModal
                      namespace={namespace!}
                      name={name!}
                      container={c}
                    >
                      {({ onClick }) => (
                        <Tooltip title={<FormattedMessage id="warmupDirect" />} zIndex={0}>
                          <Button
                            className="action-button"
                            onClick={onClick}
                            icon={<WarmupIcon />}
                          />
                        </Tooltip>
                      )}
                    </WarmupModal>

                    <StatsModal
                      namespace={namespace!}
                      name={name!}
                      container={c}
                    >
                      {({ onClick }) => (
                        <Tooltip title="Stats" zIndex={0}>
                          <Button
                            className="action-button"
                            onClick={onClick}
                            icon={<StatsIcon />}
                          />
                        </Tooltip>
                      )}
                    </StatsModal>

                    {isMountPod(pod) &&
                    !versionData?.disableGraceUpgrade &&
                    supportBinarySmoothUpgrade(pod, c.image) ? (
                      <UpgradeModal
                        namespace={namespace!}
                        name={name!}
                        recreate={false}
                      >
                        {({ onClick }) => (
                          <Tooltip title="Binary Upgrade" zIndex={0}>
                            <Button
                              className="action-button"
                              onClick={onClick}
                              icon={<UpgradeIcon />}
                            />
                          </Tooltip>
                        )}
                      </UpgradeModal>
                    ) : null}
                  </>
                ) : null}
              </Space>
            ),
          },
        ]}
        dataSource={containerStatuses}
        rowKey={(c) => c.name}
        pagination={false}
      />
    </ProCard>
  )
}

export default Containers
