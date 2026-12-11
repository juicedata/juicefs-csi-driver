/*
 * Copyright 2025 Juicedata Inc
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

import React from 'react'
import { ProDescriptions } from '@ant-design/pro-components'
import { Divider, Tag } from 'antd'
import { FormattedMessage } from 'react-intl'

import PVCWithSelector from '@/components/config/pvc-with-selector.tsx'
import { KeyValue, mountPodPatch, TriState } from '@/types/config.ts'
import { MountPatchCacheDir, PVCWithPod } from '@/types/k8s.ts'
import {
  formatMatchExpressions,
  getPatchNodeSelector,
} from '@/utils/patch-analysis.ts'

const describeEnv = (env: NonNullable<mountPodPatch['env']>[number]) => {
  if (env.valueFrom?.configMapKeyRef) {
    const { name, key } = env.valueFrom.configMapKeyRef
    return ['ConfigMap', name, key].filter(Boolean).join('/')
  }
  if (env.valueFrom?.secretKeyRef) {
    const { name, key } = env.valueFrom.secretKeyRef
    return ['Secret', name, key].filter(Boolean).join('/')
  }
  if (env.valueFrom?.fieldRef) {
    return env.valueFrom.fieldRef.fieldPath ?? ''
  }
  if (env.valueFrom?.resourceFieldRef) {
    return env.valueFrom.resourceFieldRef.resource ?? ''
  }
  return env.value ?? ''
}

const describeCacheDir = (cacheDir: MountPatchCacheDir) => {
  switch (cacheDir.type) {
    case 'HostPath':
      return cacheDir.path || '""'
    case 'PVC':
      return cacheDir.name || '""'
    case 'EmptyDir': {
      const fields = [
        cacheDir.medium && `medium: ${cacheDir.medium}`,
        cacheDir.sizeLimit && `sizeLimit: ${cacheDir.sizeLimit}`,
      ].filter(Boolean)
      return fields.join(', ') || '{}'
    }
    default:
      return '{}'
  }
}

const BoolTag: React.FC<{ value?: TriState | boolean }> = ({ value }) => {
  if (value === undefined || value === 'default') return <>-</>
  const isOn = value === true || value === 'on'
  return isOn ? (
    <Tag color="success" style={{ marginInlineEnd: 0 }}>
      <FormattedMessage id="enabled" />
    </Tag>
  ) : (
    <Tag style={{ marginInlineEnd: 0 }}>
      <FormattedMessage id="disabled" />
    </Tag>
  )
}

const MountPodPatchDetail: React.FC<{
  patch: mountPodPatch
  pvcs?: PVCWithPod[]
}> = (props) => {
  const { patch, pvcs } = props
  const kvDescribe = (kv?: KeyValue[]) => {
    if (!kv || !kv.length) return null
    return (
      <div className="config-code-list">
        {kv.map((value, index) => (
          <span key={index} className="inlinecode">
            {value.key}: {value.value}
          </span>
        ))}
      </div>
    )
  }

  const nodeSelector = getPatchNodeSelector(patch)

  return (
    <div className="config-patch-detail">
      {(patch.pvcSelector || nodeSelector) && (
        <section className="config-subsection">
          <div className="config-subsection-title">
            <FormattedMessage id="selector" />
          </div>
          <ProDescriptions
            size="small"
            column={{ xs: 1, sm: 1, md: 3, lg: 3, xl: 3, xxl: 3 }}
            dataSource={patch.pvcSelector ?? {}}
            columns={[
              {
                title: <FormattedMessage id="pvcLabelMatch" />,
                key: 'pvcLabelMatch',
                render: () => kvDescribe(patch.pvcSelector?.matchLabels) || '-',
              },
              {
                title: <FormattedMessage id="pvcName" />,
                key: 'pvcName',
                dataIndex: ['matchName'],
              },
              {
                title: <FormattedMessage id="scName" />,
                key: 'scName',
                dataIndex: ['matchStorageClassName'],
              },
              ...(patch.pvcSelector?.matchExpressions?.length
                ? [
                    {
                      title: 'matchExpressions',
                      key: 'matchExpressions',
                      render: () => (
                        <span className="inlinecode">
                          {formatMatchExpressions(
                            patch.pvcSelector?.matchExpressions,
                          )}
                        </span>
                      ),
                    },
                  ]
                : []),
              ...(nodeSelector
                ? [
                    {
                      title: 'nodeSelector',
                      key: 'nodeSelector',
                      render: () => {
                        const pairs = Object.entries(
                          nodeSelector.matchLabels ?? {},
                        ).map(([key, value]) => ({ key, value }))
                        return kvDescribe(pairs) || 'matchExpressions'
                      },
                    },
                  ]
                : []),
            ]}
          />
          <Divider className="config-subsection-divider" />
        </section>
      )}

      <section className="config-subsection">
        <div className="config-subsection-title">
          <FormattedMessage id="basicPatch" />
        </div>
        <ProDescriptions
          size="small"
          column={{ xs: 1, sm: 1, md: 2, lg: 2, xl: 2, xxl: 2 }}
          dataSource={patch}
          columns={[
            {
              title: <FormattedMessage id="ceImage" />,
              key: 'ceMountImage',
              render: () =>
                patch.ceMountImage ? (
                  <span className="inlinecode">{patch.ceMountImage}</span>
                ) : (
                  '-'
                ),
            },
            {
              title: <FormattedMessage id="eeImage" />,
              key: 'eeMountImage',
              render: () =>
                patch.eeMountImage ? (
                  <span className="inlinecode">{patch.eeMountImage}</span>
                ) : (
                  '-'
                ),
            },
            {
              title: <FormattedMessage id="labels" />,
              key: 'labels',
              render: () => kvDescribe(patch.labels) || '-',
            },
            {
              title: <FormattedMessage id="annotations" />,
              key: 'annotations',
              render: () => kvDescribe(patch.annotations) || '-',
            },
            {
              title: <FormattedMessage id="mountOptions" />,
              key: 'mountOptions',
              render: () => {
                if (!patch.mountOptions || !patch.mountOptions.length) {
                  return '-'
                }
                return (
                  <div className="config-code-list">
                    {patch.mountOptions.map((value, index) => (
                      <span key={index} className="inlinecode">
                        {value.value}
                      </span>
                    ))}
                  </div>
                )
              },
            },
            {
              title: <FormattedMessage id="envs" />,
              key: 'envs',
              render: () => {
                if (!patch.env || !patch.env.length) {
                  return '-'
                }
                return (
                  <div className="config-code-list">
                    {patch.env.map((value, index) => (
                      <span key={index} className="inlinecode">
                        {value.name}: {describeEnv(value)}
                      </span>
                    ))}
                  </div>
                )
              },
            },
            {
              title: <FormattedMessage id="resourceRequests" />,
              key: 'resourceRequests',
              render: () =>
                patch.resources?.requests &&
                (patch.resources.requests.cpu ||
                  patch.resources.requests.memory) ? (
                  <div className="config-detail-item-container">
                    {patch.resources.requests.cpu && (
                      <span className="config-resource-metric">
                        <FormattedMessage id="cpu" />:{' '}
                        <span className="inlinecode">
                          {patch.resources.requests.cpu}
                        </span>
                      </span>
                    )}
                    {patch.resources.requests.memory && (
                      <span className="config-resource-metric">
                        <FormattedMessage id="memory" />:{' '}
                        <span className="inlinecode">
                          {patch.resources.requests.memory}
                        </span>
                      </span>
                    )}
                  </div>
                ) : (
                  '-'
                ),
            },
            {
              title: <FormattedMessage id="resourceLimits" />,
              key: 'resourceLimits',
              render: () =>
                patch.resources?.limits &&
                (patch.resources.limits.cpu ||
                  patch.resources.limits.memory) ? (
                  <div className="config-detail-item-container">
                    {patch.resources.limits.cpu && (
                      <span className="config-resource-metric">
                        <FormattedMessage id="cpu" />:{' '}
                        <span className="inlinecode">
                          {patch.resources.limits.cpu}
                        </span>
                      </span>
                    )}
                    {patch.resources.limits.memory && (
                      <span className="config-resource-metric">
                        <FormattedMessage id="memory" />:{' '}
                        <span className="inlinecode">
                          {patch.resources.limits.memory}
                        </span>
                      </span>
                    )}
                  </div>
                ) : (
                  '-'
                ),
            },
            {
              title: 'hostNetwork',
              key: 'hostNetwork',
              render: () => <BoolTag value={patch.hostNetwork} />,
            },
            {
              title: 'hostPID',
              key: 'hostPID',
              render: () => <BoolTag value={patch.hostPID} />,
            },
            ...(['imagePullPolicy', 'dnsPolicy'] as const).map((k) => ({
              title: k,
              key: k,
              render: () =>
                patch[k] ? <span className="inlinecode">{patch[k]}</span> : '-',
            })),
            {
              title: 'terminationGracePeriodSeconds',
              key: 'terminationGracePeriodSeconds',
              render: () =>
                patch.terminationGracePeriodSeconds !== undefined ? (
                  <span className="inlinecode">
                    {patch.terminationGracePeriodSeconds}
                  </span>
                ) : (
                  '-'
                ),
            },
            {
              title: <FormattedMessage id="cacheDir" />,
              key: 'cache',
              render: () => {
                return patch.cacheDirs && patch.cacheDirs.length != 0 ? (
                  <div className="config-code-list">
                    {patch.cacheDirs.map((value, index) => (
                      <span key={index} className="inlinecode">
                        {value.type}: {describeCacheDir(value)}
                      </span>
                    ))}
                  </div>
                ) : (
                  '-'
                )
              },
            },
          ]}
        />
      </section>

      {(!pvcs || pvcs.length > 0) && (
        <>
          <Divider className="config-subsection-divider" />
          <PVCWithSelector pvcs={pvcs} />
        </>
      )}
    </div>
  )
}

export default MountPodPatchDetail
