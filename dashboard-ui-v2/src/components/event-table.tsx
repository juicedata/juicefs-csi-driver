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

import React, { useMemo } from 'react'
import { ProCard } from '@ant-design/pro-components'
import { Alert, Table } from 'antd'
import { Event } from 'kubernetes-types/core/v1'
import { FormattedMessage } from 'react-intl'

import { useEvents } from '@/hooks/use-api'

const getEventTimestamp = (event: Event) =>
  event.series?.lastObservedTime ||
  event.lastTimestamp ||
  event.eventTime ||
  event.firstTimestamp ||
  event.metadata?.creationTimestamp ||
  ''

const getEventTime = (event: Event) => {
  const ts = getEventTimestamp(event)
  if (!ts) {
    return 0
  }
  const ms = new Date(ts).getTime()
  return Number.isNaN(ms) ? 0 : ms
}

const getEventSource = (event: Event) =>
  event.reportingComponent || event.source?.component || ''

const compareEventTime = (a: Event, b: Event) => {
  const diff = getEventTime(a) - getEventTime(b)
  if (diff !== 0) {
    return diff
  }
  return (a.metadata?.name || '').localeCompare(b.metadata?.name || '')
}

const EventTable: React.FC<{
  source: 'pod' | 'pv' | 'pvc' | 'cachegroup'
  name: string
  namespace?: string
}> = ({ source, namespace, name }) => {
  const { data, error, isLoading } = useEvents(source, namespace, name)

  const sortedData = useMemo(() => {
    if (!data) {
      return data
    }
    return [...data].sort((a, b) => compareEventTime(b, a))
  }, [data])

  return (
    <ProCard title={<FormattedMessage id="event" />}>
      {source === 'cachegroup' && error && (
        <Alert type="error" message={<FormattedMessage id="eventLoadFailed" />} />
      )}
      <Table<Event>
        loading={isLoading}
        locale={source === 'cachegroup' ? { emptyText: <FormattedMessage id="noRecords" /> } : undefined}
        columns={[
          {
            title: <FormattedMessage id="type" />,
            dataIndex: 'type',
            sorter: (a, b) => (a.type || '').localeCompare(b.type || ''),
            render: (value) =>
              source === 'cachegroup' && (value === 'Normal' || value === 'Warning')
                ? <FormattedMessage id={value === 'Normal' ? 'cacheEventNormal' : 'cacheEventWarning'} />
                : value,
          },
          {
            title: <FormattedMessage id="reason" />,
            dataIndex: 'reason',
            sorter: (a, b) => (a.reason || '').localeCompare(b.reason || ''),
          },
          {
            title: <FormattedMessage id="createAt" />,
            key: 'time',
            width: 160,
            defaultSortOrder: 'descend',
            sorter: compareEventTime,
            render: (_, record) => {
              const t = getEventTimestamp(record)
              return t ? new Date(t).toLocaleString() : '-'
            },
          },
          {
            title: <FormattedMessage id="from" />,
            key: 'from',
            sorter: (a, b) =>
              getEventSource(a).localeCompare(getEventSource(b)),
            render: (_, record) => getEventSource(record),
          },
          {
            title: <FormattedMessage id="message" />,
            dataIndex: 'message',
          },
        ]}
        dataSource={sortedData}
        size="small"
        pagination={false}
        rowKey={(c) => c.metadata?.uid || ''}
      />
    </ProCard>
  )
}

export default EventTable
