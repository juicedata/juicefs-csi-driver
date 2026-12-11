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
import { ProColumns, ProTable } from '@ant-design/pro-components'
import {
  Button,
  Tooltip,
  type TablePaginationConfig,
  type TableProps,
} from 'antd'
import { FormattedMessage } from 'react-intl'
import { Link } from 'react-router-dom'

import PodDiffModal from '@/components/pod-diff-modal.tsx'
import { useConfigDiff } from '@/hooks/cm-api.ts'
import { DiffIcon } from '@/icons'
import { PodDiffConfig } from '@/types/k8s.ts'

const PodToUpgradeTable: React.FC<{
  nodeName?: string
  uniqueId?: string
  setDiffPods: (podDiff: PodDiffConfig[]) => void
  enabled?: boolean
}> = (props) => {
  const { nodeName, uniqueId, setDiffPods, enabled = true } = props
  const [pagination, setPagination] = useState<TablePaginationConfig>({
    current: 1,
    pageSize: 10,
    total: 0,
  })
  const [activeDiff, setActiveDiff] = useState<PodDiffConfig | null>(null)

  useEffect(() => {
    setPagination((prev) => ({ ...prev, current: 1 }))
  }, [nodeName, uniqueId])

  const { data: diffPods, isValidating: diffLoading } = useConfigDiff(
    nodeName || '',
    uniqueId || '',
    pagination.pageSize,
    pagination.current,
    enabled,
  )

  const handleTableChange: TableProps<PodDiffConfig>['onChange'] = (
    nextPagination,
  ) => {
    setPagination(nextPagination)
  }

  useEffect(() => {
    setPagination((prev) => ({ ...prev, total: diffPods?.total || 0 }))
  }, [diffPods?.total])

  useEffect(() => {
    setDiffPods(diffPods?.pods || [])
  }, [diffPods, setDiffPods])

  const upgradeColumn: ProColumns<PodDiffConfig>[] = [
    {
      title: <FormattedMessage id="diffMountPodName" />,
      key: 'name',
      render: (_, podUpgrade) => (
        <>
          {podUpgrade?.pod.metadata?.namespace || '' ? (
            <Link
              to={`/syspods/${podUpgrade.pod.metadata?.namespace || ''}/${podUpgrade.pod.metadata?.name}/`}
            >
              {podUpgrade.pod.metadata?.name}
            </Link>
          ) : (
            `${podUpgrade.pod.metadata?.name}`
          )}
        </>
      ),
    },
    {
      title: <FormattedMessage id="diff" />,
      key: 'diff',
      width: 100,
      render: (_, podDiff) => (
        <Tooltip title={<FormattedMessage id="clickToViewDetail" />}>
          <Button
            icon={<DiffIcon />}
            onClick={() => setActiveDiff(podDiff)}
          />
        </Tooltip>
      ),
    },
  ]

  return (
    <>
      <ProTable<PodDiffConfig>
        className="diff-pods-table"
        columns={upgradeColumn}
        dataSource={diffPods?.pods}
        loading={diffLoading}
        onChange={handleTableChange}
        search={false}
        cardProps={{ bodyStyle: { padding: 0 } }}
        pagination={diffPods?.total ? pagination : false}
        options={false}
        rowKey={(row) => row.pod.metadata!.uid!}
      />
      <PodDiffModal
        open={activeDiff !== null}
        onClose={() => setActiveDiff(null)}
        title={activeDiff?.pod.metadata?.name}
        oldSetting={activeDiff?.oldSetting}
        newSetting={activeDiff?.newSetting}
      />
    </>
  )
}

export default PodToUpgradeTable
