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
  onStatusChange: (status: { hasTargets: boolean; loading: boolean }) => void
  enabled?: boolean
}> = (props) => {
  const { nodeName, uniqueId, onStatusChange, enabled = true } = props
  const filterKey = `${nodeName || ''}\0${uniqueId || ''}`
  const [pageState, setPageState] = useState<{
    filterKey: string
    current: number
    pageSize: number
  }>({
    filterKey,
    current: 1,
    pageSize: 10,
  })
  const [activePod, setActivePod] = useState<{
    namespace: string
    name: string
  } | null>(null)

  const currentPage = pageState.filterKey === filterKey ? pageState.current : 1
  const pageSize = pageState.pageSize

  useEffect(() => {
    setPageState((prev) =>
      prev.filterKey === filterKey
        ? prev
        : { filterKey, current: 1, pageSize: prev.pageSize },
    )
  }, [filterKey])

  const { data: diffPods, isValidating: diffLoading } = useConfigDiff(
    nodeName || '',
    uniqueId || '',
    pageSize,
    currentPage,
    enabled,
  )

  const handleTableChange: TableProps<PodDiffConfig>['onChange'] = (
    nextPagination: TablePaginationConfig,
  ) => {
    setPageState({
      filterKey,
      current: nextPagination.current || 1,
      pageSize: nextPagination.pageSize || pageSize,
    })
  }

  const total = enabled ? diffPods?.total || 0 : 0
  const loading = enabled && diffLoading

  useEffect(() => {
    onStatusChange({
      hasTargets: total > 0,
      loading,
    })
  }, [total, loading, onStatusChange])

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
      render: (_, podDiff) => {
        const ns = podDiff.pod.metadata?.namespace || ''
        const name = podDiff.pod.metadata?.name || ''
        return (
          <Tooltip title={<FormattedMessage id="clickToViewDetail" />}>
            <Button
              icon={<DiffIcon />}
              disabled={!ns || !name}
              onClick={() => setActivePod({ namespace: ns, name })}
            />
          </Tooltip>
        )
      },
    },
  ]

  return (
    <>
      <ProTable<PodDiffConfig>
        className="diff-pods-table"
        columns={upgradeColumn}
        dataSource={enabled ? diffPods?.pods : []}
        loading={loading}
        onChange={handleTableChange}
        search={false}
        cardProps={{ bodyStyle: { padding: 0 } }}
        pagination={
          total
            ? {
                current: currentPage,
                pageSize,
                total,
              }
            : false
        }
        options={false}
        rowKey={(row) => row.pod.metadata!.uid!}
      />
      <PodDiffModal
        open={activePod !== null}
        onClose={() => setActivePod(null)}
        title={activePod?.name}
        podNamespace={activePod?.namespace}
        podName={activePod?.name}
      />
    </>
  )
}

export default PodToUpgradeTable
