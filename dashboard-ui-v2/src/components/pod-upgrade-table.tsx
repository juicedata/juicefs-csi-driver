/*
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

import React, { useEffect, useState } from 'react'
import { ProCard, ProColumns, ProTable } from '@ant-design/pro-components'
import {
  Button,
  Tooltip,
  type TablePaginationConfig,
  type TableProps,
} from 'antd'
import { Badge } from 'antd/lib'
import { FormattedMessage } from 'react-intl'
import { Link } from 'react-router-dom'

import PodDiffModal from '@/components/pod-diff-modal.tsx'
import { useUpgradeJobDiff } from '@/hooks/job-api.ts'
import { DiffIcon } from '@/icons'
import { PodDiffConfig, UpgradeJobWithDiff } from '@/types/k8s.ts'
import { getUpgradeStatusBadge } from '@/utils'
import { getUpgradeStatusKey } from '@/utils/upgrade'

interface UpgradeType {
  key: string
  statusKey: string
  name: string
  namespace?: string
  status: string
}

const PodUpgradeTable: React.FC<{
  upgradeJob?: UpgradeJobWithDiff
  diffStatus: Map<string, string>
  failReasons: Map<string, string>
}> = (props) => {
  const { upgradeJob, diffStatus, failReasons } = props
  const [podMap, setPodMap] = useState<Map<string, PodDiffConfig>>()
  const [mountPods, setMountPods] = useState<UpgradeType[]>([])
  const [pagination, setPagination] = useState<TablePaginationConfig>({
    current: 1,
    pageSize: 10,
    total: 0,
  })
  const [upgradeType, setUpgradeType] = useState<string>('mountPod')
  const [activeTarget, setActiveTarget] = useState<{
    statusKey: string
    title: string
    podNamespace?: string
    podName?: string
    isSidecar: boolean
  } | null>(null)

  const { data: sidecarDiffs, isLoading: sidecarDiffsLoading } =
    useUpgradeJobDiff(
      upgradeJob?.job?.metadata?.name || '',
      upgradeType === 'sidecar',
    )

  useEffect(() => {
    const newMap = new Map<string, PodDiffConfig>()
    upgradeJob?.diffs?.forEach((poddiff) => {
      const podName = poddiff.pod?.metadata?.name || ''
      if (podName) {
        newMap.set(podName, poddiff)
      }
    })
    setPodMap(newMap)
    const pods = upgradeJob?.config.batches.map((mp): UpgradeType[] => {
      return mp.map((podUpgrade) => {
        return {
          key: getUpgradeStatusKey(podUpgrade),
          statusKey: getUpgradeStatusKey(podUpgrade),
          name: podUpgrade.name,
          namespace: podUpgrade.namespace,
          status: diffStatus.get(getUpgradeStatusKey(podUpgrade)) || '',
        }
      })
    })
    const mountPodUpgrades: UpgradeType[] = []
    if (pods) {
      for (let i = 0; i < (pods.length || 0); i++) {
        for (let j = 0; j < (pods[i].length || 0); j++) {
          mountPodUpgrades.push(pods[i][j])
        }
      }
    }
    setMountPods(mountPodUpgrades)
    setPagination((prev) => ({
      ...prev,
      total: getUpgradeTableTotal(upgradeJob, mountPodUpgrades.length),
    }))
    const type = getUpgradeType(upgradeJob)
    setUpgradeType(type)
  }, [upgradeJob, diffStatus])

  const handleTableChange: TableProps<UpgradeType>['onChange'] = (
    nextPagination,
  ) => {
    setPagination(nextPagination)
  }
  const getUpgradeTableTitle = (): string => {
    if (upgradeType === 'sidecar') {
      return 'Application Pods'
    }
    return 'Mount Pods'
  }

  const upgradeColumn: ProColumns<UpgradeType>[] = [
    {
      title: getUpgradeTableTitle(),
      key: 'name',
      render: (_, podUpgrade) => {
        if (upgradeType === 'sidecar') {
          const ns = podUpgrade.namespace || upgradeJob?.config?.namespace || ''
          return ns ? (
            <Link to={`/pods/${ns}/${podUpgrade.name}/`}>
              {podUpgrade.name}
            </Link>
          ) : (
            `${podUpgrade.name}`
          )
        }
        const ns = podMap?.get(podUpgrade.name)?.pod.metadata?.namespace || ''
        return ns ? (
          <Link to={`/syspods/${ns}/${podUpgrade.name}/`}>
            {podUpgrade.name}
          </Link>
        ) : (
          `${podUpgrade.name}`
        )
      },
    },
    {
      title: <FormattedMessage id="upgradeStatus" />,
      key: 'status',
      render: (_, podUpgrade) => {
        const podStatus = getPodUpgradeStatus(
          diffStatus.get(podUpgrade.statusKey) || 'pending',
        )
        return (
          <>
            {podStatus !== 'fail' ? (
              <Badge
                status={getUpgradeStatusBadge(podStatus)}
                text={podStatus}
              />
            ) : (
              <Tooltip title={failReasons.get(podUpgrade.statusKey) || ''}>
                <Badge
                  status={getUpgradeStatusBadge(podStatus)}
                  text={podStatus}
                />
              </Tooltip>
            )}
          </>
        )
      },
    },
    {
      title: <FormattedMessage id="diff" />,
      key: 'diff',
      width: 100,
      render: (_, podDiff) => {
        const isSuccess = diffStatus.get(podDiff.statusKey) === 'success'
        if (upgradeType === 'sidecar') {
          return isSuccess ? (
            <Button disabled={true} icon={<DiffIcon />} />
          ) : (
            <Tooltip title={<FormattedMessage id="clickToViewDetail" />}>
              <Button
                icon={<DiffIcon />}
                onClick={() =>
                  setActiveTarget({
                    statusKey: podDiff.statusKey,
                    title: podDiff.statusKey,
                    isSidecar: true,
                  })
                }
              />
            </Tooltip>
          )
        }
        const podNs = podMap?.get(podDiff.name)?.pod.metadata?.namespace || ''
        const disabled = isSuccess || !podNs
        return disabled ? (
          <Button disabled={true} icon={<DiffIcon />} />
        ) : (
          <Tooltip title={<FormattedMessage id="clickToViewDetail" />}>
            <Button
              icon={<DiffIcon />}
              onClick={() =>
                setActiveTarget({
                  statusKey: podDiff.statusKey,
                  title: podDiff.name,
                  podNamespace: podNs,
                  podName: podDiff.name,
                  isSidecar: false,
                })
              }
            />
          </Tooltip>
        )
      },
    },
  ]

  return (
    <ProCard>
      <ProTable<UpgradeType>
        columns={upgradeColumn}
        dataSource={mountPods}
        onChange={handleTableChange}
        search={false}
        pagination={pagination.total ? pagination : false}
        options={false}
        rowKey={(row) => row.key}
      />
      <PodDiffModal
        open={activeTarget !== null}
        onClose={() => setActiveTarget(null)}
        title={activeTarget?.title}
        podNamespace={activeTarget?.podNamespace}
        podName={activeTarget?.podName}
        sidecarDiff={
          activeTarget?.isSidecar
            ? sidecarDiffs?.diffs?.[activeTarget.statusKey]
            : undefined
        }
        sidecarLoading={sidecarDiffsLoading}
        isSidecar={activeTarget?.isSidecar}
      />
    </ProCard>
  )
}

export default PodUpgradeTable

const getPodUpgradeStatus = (statusFromLog: string): string => {
  return statusFromLog
}

const getUpgradeType = (upgradeJob?: UpgradeJobWithDiff): string => {
  if (upgradeJob?.config?.kind === 'sidecar') {
    return 'sidecar'
  }
  const batches = upgradeJob?.config?.batches || []
  for (const batch of batches) {
    for (const target of batch || []) {
      if (target?.containerName) {
        return 'sidecar'
      }
    }
  }
  return 'mountPod'
}

const getUpgradeTableTotal = (
  upgradeJob?: UpgradeJobWithDiff,
  localRows = 0,
): number => {
  const backendTotal = upgradeJob?.total || 0
  return Math.max(backendTotal, localRows)
}
