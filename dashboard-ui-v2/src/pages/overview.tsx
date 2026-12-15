/*
 * Copyright 2026 Juicedata Inc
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
import {
  CheckCircleFilled,
  CloseCircleFilled,
  ExclamationCircleFilled,
  QuestionCircleOutlined,
  ReloadOutlined,
} from '@ant-design/icons'
import { PageContainer } from '@ant-design/pro-components'
import {
  Alert,
  Button,
  Card,
  Empty,
  Skeleton,
  Space,
  Table,
  Tag,
  theme,
  Tooltip,
  Typography,
} from 'antd'
import { FormattedMessage, useIntl } from 'react-intl'
import { Link, useNavigate } from 'react-router-dom'

import {
  ComponentStatus,
  ImageCount,
  OverviewEvent,
  OverviewIssue,
  PhaseSummary,
  Release,
  releaseRepos,
  useLatestRelease,
  useOverview,
} from '@/hooks/overview-api.ts'

const { Text } = Typography

const docsBase = (locale: string) =>
  locale.startsWith('zh')
    ? 'https://juicefs.com/docs/zh/csi'
    : 'https://juicefs.com/docs/csi'

// detailLink maps an object reported by the overview API to its dashboard page.
const detailLink = (kind: string, ns?: string, name?: string) => {
  switch (kind) {
    case 'Pod':
      return `/syspods/${ns}/${name}`
    case 'AppPod':
      return `/pods/${ns}/${name}`
    case 'PersistentVolume':
      return `/pvs/${name}`
    case 'PersistentVolumeClaim':
      return `/pvcs/${ns}/${name}`
    case 'CacheGroup':
      return `/cachegroups/${ns}/${name}`
    case 'WarmUp':
      return `/warmups/${ns}/${name}`
    case 'Sync':
      return `/syncs/${ns}/${name}`
    default:
      return undefined
  }
}

const ObjectRef: React.FC<{ kind: string; ns?: string; name: string }> = ({
  kind,
  ns,
  name,
}) => {
  const to = detailLink(kind, ns, name)
  const label = ns ? `${ns}/${name}` : name
  return (
    <Space size={4} wrap={false}>
      <Text type="secondary">{kind}</Text>
      {to ? <Link to={to}>{label}</Link> : <Text>{label}</Text>}
    </Space>
  )
}

// Status is never color alone: every state carries an icon and a label.
const StatusTag: React.FC<{
  state: 'ok' | 'warning' | 'critical' | 'unknown'
  children: React.ReactNode
}> = ({ state, children }) => {
  const props = {
    ok: { color: 'success', icon: <CheckCircleFilled /> },
    warning: { color: 'warning', icon: <ExclamationCircleFilled /> },
    critical: { color: 'error', icon: <CloseCircleFilled /> },
    unknown: { color: 'default', icon: <QuestionCircleOutlined /> },
  }[state]
  return (
    <Tag color={props.color} icon={props.icon} style={{ marginInlineEnd: 0 }}>
      {children}
    </Tag>
  )
}

const ReleaseLink: React.FC<{ release?: Release; loading: boolean }> = ({
  release,
  loading,
}) => {
  if (release) {
    return (
      <Tooltip title={new Date(release.publishedAt).toLocaleDateString()}>
        <a href={release.url} target="_blank" rel="noreferrer">
          {release.tag}
        </a>
      </Tooltip>
    )
  }
  if (loading) return <Text type="secondary">…</Text>
  return (
    <Tooltip title={<FormattedMessage id="latestReleaseUnavailable" />}>
      <Text type="secondary">-</Text>
    </Tooltip>
  )
}

const PhaseLine: React.FC<{ summary?: PhaseSummary; order: string[] }> = ({
  summary,
  order,
}) => {
  const entries = Object.entries(summary?.byPhase ?? {}).sort(
    ([a], [b]) =>
      (order.indexOf(a) + 1 || 99) - (order.indexOf(b) + 1 || 99),
  )
  if (!entries.length) return <Text type="secondary">-</Text>
  return (
    <Text type="secondary" style={{ fontSize: 12 }}>
      {entries.map(([phase, n]) => `${phase || '-'} ${n}`).join(' · ')}
    </Text>
  )
}

const StatTile: React.FC<{
  title: React.ReactNode
  value: React.ReactNode
  suffix?: React.ReactNode
  footer?: React.ReactNode
  to?: string
  state?: 'ok' | 'warning' | 'critical'
}> = ({ title, value, suffix, footer, to, state }) => {
  const navigate = useNavigate()
  const { token } = theme.useToken()
  const accent =
    state === 'critical'
      ? token.colorError
      : state === 'warning'
        ? token.colorWarning
        : undefined
  return (
    <Card
      size="small"
      hoverable={!!to}
      onClick={to ? () => navigate(to) : undefined}
      style={{
        height: '100%',
        borderTop: accent ? `2px solid ${accent}` : undefined,
      }}
    >
      <Text type="secondary">{title}</Text>
      <div style={{ margin: '4px 0', lineHeight: 1.2 }}>
        <span
          style={{
            fontSize: 28,
            fontWeight: 600,
            fontVariantNumeric: 'tabular-nums',
          }}
        >
          {value}
        </span>
        {suffix !== undefined && (
          <Text type="secondary" style={{ marginLeft: 4 }}>
            {suffix}
          </Text>
        )}
      </div>
      <div style={{ minHeight: 20 }}>{footer}</div>
    </Card>
  )
}

const relative = (
  intl: ReturnType<typeof useIntl>,
  iso: string,
): string => {
  const mins = Math.round((Date.parse(iso) - Date.now()) / 60000)
  return Math.abs(mins) < 60
    ? intl.formatRelativeTime(mins, 'minute', { numeric: 'auto' })
    : intl.formatRelativeTime(Math.round(mins / 60), 'hour')
}

// EllipsisCell truncates long text in a table cell and shows the full text
// in a tooltip on hover.
const EllipsisCell: React.FC<{ text?: string; code?: boolean }> = ({
  text,
  code,
}) => {
  if (!text) return <Text type="secondary">-</Text>
  return (
    <Tooltip
      placement="top"
      title={text}
      styles={{
        root: { maxWidth: 'min(560px, calc(100vw - 32px))' },
        body: { whiteSpace: 'pre-wrap', wordBreak: 'break-word' },
      }}
    >
      {/* a block box clipped to the cell, so the tooltip anchors to what is
          visible rather than to the full, overflowing text */}
      <div
        style={{
          overflow: 'hidden',
          textOverflow: 'ellipsis',
          whiteSpace: 'nowrap',
        }}
      >
        {code ? <code>{text}</code> : text}
      </div>
    </Tooltip>
  )
}

const componentLabel: Record<ComponentStatus['name'], string> = {
  controller: 'CSI Controller',
  node: 'CSI Node',
  dashboard: 'Dashboard',
  operator: 'JuiceFS Operator',
  mountpod: 'Mount Pod',
}

const Overview: React.FC = () => {
  const intl = useIntl()
  const { token } = theme.useToken()
  const { data, isLoading, mutate, isValidating } = useOverview()
  const csiRelease = useLatestRelease(releaseRepos.csi)
  const operatorRelease = useLatestRelease(releaseRepos.operator)
  const docs = docsBase(intl.locale)

  if (isLoading || !data) {
    return (
      <PageContainer header={{ title: <FormattedMessage id="overview" /> }}>
        <Card>
          <Skeleton active />
        </Card>
      </PageContainer>
    )
  }

  const critical = data.issues.filter((i) => i.level === 'critical').length
  const warnings = data.issueTotal - critical
  const comps = Object.fromEntries(data.components.map((c) => [c.name, c]))
  const csiNode = comps['node']
  const mp = data.mountPods
  const mpAbnormal = mp.pending + mp.notReady + mp.failed

  const componentRows = data.components.map((c) => ({
    ...c,
    release:
      c.name === 'mountpod'
        ? undefined
        : c.name === 'operator'
          ? operatorRelease
          : csiRelease,
  }))

  return (
    <PageContainer
      header={{
        title: <FormattedMessage id="overview" />,
        subTitle: (
          <Text type="secondary">
            <FormattedMessage
              id="overviewSubtitle"
              values={{ ns: data.sysNamespace }}
            />
          </Text>
        ),
        extra: [
          <Button
            key="refresh"
            icon={<ReloadOutlined spin={isValidating} />}
            onClick={() => {
              void mutate()
            }}
          >
            <FormattedMessage id="refresh" />
          </Button>,
        ],
      }}
    >
      <Space direction="vertical" size={16} style={{ width: '100%' }}>
        {critical > 0 ? (
          <Alert
            type="error"
            showIcon
            message={
              <FormattedMessage
                id="healthCritical"
                values={{ critical, warnings }}
              />
            }
          />
        ) : warnings > 0 ? (
          <Alert
            type="warning"
            showIcon
            message={
              <FormattedMessage id="healthWarning" values={{ warnings }} />
            }
          />
        ) : !data.errors?.length ? (
          <Alert
            type="success"
            showIcon
            message={<FormattedMessage id="healthOk" />}
          />
        ) : null}
        {!!data.errors?.length && (
          <Alert
            type="warning"
            showIcon
            message={<FormattedMessage id="overviewPartial" />}
            description={data.errors.join('; ')}
          />
        )}

        <div
          style={{
            display: 'grid',
            gap: 16,
            gridTemplateColumns: 'repeat(auto-fit, minmax(140px, 1fr))',
          }}
        >
          <StatTile
            title="PV"
            value={data.pvs.total}
            to="/pvs"
            state={
              (data.pvs.byPhase['Failed'] ?? 0) > 0
                ? 'critical'
                : (data.pvs.byPhase['Released'] ?? 0) > 0
                  ? 'warning'
                  : undefined
            }
            footer={
              <PhaseLine
                summary={data.pvs}
                order={['Bound', 'Available', 'Released', 'Failed']}
              />
            }
          />
          <StatTile
            title="PVC"
            value={data.pvcs.total}
            to="/pvcs"
            state={
              (data.pvcs.byPhase['Lost'] ?? 0) > 0
                ? 'critical'
                : (data.pvcs.byPhase['Pending'] ?? 0) > 0
                  ? 'warning'
                  : undefined
            }
            footer={
              <PhaseLine
                summary={data.pvcs}
                order={['Bound', 'Pending', 'Lost']}
              />
            }
          />
          <StatTile
            title={<FormattedMessage id="appPods" />}
            value={data.appPods.ready}
            suffix={`/ ${data.appPods.total}`}
            to="/pods"
            state={data.appPods.mountStuck > 0 ? 'warning' : undefined}
            footer={
              <Text type="secondary" style={{ fontSize: 12 }}>
                <FormattedMessage
                  id="appPodsFooter"
                  values={{
                    pending: data.appPods.pending,
                    sidecar: data.appPods.sidecar,
                  }}
                />
              </Text>
            }
          />
          <StatTile
            title={<FormattedMessage id="mountPods" />}
            value={mp.running}
            suffix={`/ ${mp.total}`}
            to="/syspods?type=mount"
            state={mpAbnormal > 0 ? 'critical' : undefined}
            footer={
              <Text type="secondary" style={{ fontSize: 12 }}>
                <FormattedMessage
                  id="mountPodsFooter"
                  values={{
                    abnormal: mpAbnormal,
                    nodes: mp.nodes,
                    restarted: mp.restarted,
                  }}
                />
              </Text>
            }
          />
          <StatTile
            title="CSI Node"
            value={csiNode?.ready ?? 0}
            suffix={`/ ${csiNode?.total ?? 0}`}
            to="/syspods?type=csi"
            state={
              !csiNode?.total || csiNode.ready < csiNode.total
                ? 'critical'
                : undefined
            }
            footer={
              <Tooltip
                title={<FormattedMessage id="csiCoverageHint" />}
              >
                <Text type="secondary" style={{ fontSize: 12 }}>
                  <FormattedMessage
                    id="csiCoverage"
                    values={{
                      withCSI: data.nodes.withCSI,
                      total: data.nodes.total,
                    }}
                  />
                </Text>
              </Tooltip>
            }
          />
          <StatTile
            title="StorageClass"
            value={data.storageClasses}
            to="/storageclass"
          />
          <StatTile
            title={<FormattedMessage id="cacheGroup" />}
            value={
              data.cacheGroups.installed
                ? (data.cacheGroups.byPhase['Ready'] ?? 0)
                : '-'
            }
            suffix={
              data.cacheGroups.installed
                ? `/ ${data.cacheGroups.total}`
                : undefined
            }
            to={data.cacheGroups.installed ? '/cachegroups' : undefined}
            state={
              data.cacheGroups.installed &&
              (data.cacheGroups.byPhase['Ready'] ?? 0) < data.cacheGroups.total
                ? 'warning'
                : undefined
            }
            footer={
              <Text type="secondary" style={{ fontSize: 12 }}>
                {data.cacheGroups.installed ? (
                  <FormattedMessage
                    id="jobsFooter"
                    values={{
                      warmups: data.warmUps.total,
                      syncs: data.syncs.total,
                    }}
                  />
                ) : (
                  <FormattedMessage id="operatorNotInstalled" />
                )}
              </Text>
            }
          />
        </div>

        {data.issueTotal > 0 && (
          <Card
            size="small"
            title={<FormattedMessage id="issues" />}
            extra={
              data.issueTotal > data.issues.length && (
                <Text type="secondary">
                  <FormattedMessage
                    id="issuesTruncated"
                    values={{ shown: data.issues.length, total: data.issueTotal }}
                  />
                </Text>
              )
            }
          >
            <Table<OverviewIssue>
              size="small"
              rowKey={(r) => `${r.kind}/${r.namespace}/${r.name}/${r.reason}`}
              dataSource={data.issues}
              scroll={{ x: 760 }}
              pagination={
                data.issues.length > 10 ? { pageSize: 10, size: 'small' } : false
              }
              columns={[
                {
                  title: <FormattedMessage id="level" />,
                  dataIndex: 'level',
                  width: 110,
                  render: (level: OverviewIssue['level']) => (
                    <StatusTag state={level}>
                      <FormattedMessage id={`level_${level}`} />
                    </StatusTag>
                  ),
                },
                {
                  title: <FormattedMessage id="object" />,
                  key: 'object',
                  render: (_, r) => (
                    <ObjectRef kind={r.kind} ns={r.namespace} name={r.name} />
                  ),
                },
                {
                  title: <FormattedMessage id="reason" />,
                  dataIndex: 'reason',
                  width: 170,
                  render: (reason: string) => (
                    <Tooltip
                      title={intl.formatMessage({
                        id: `issue_${reason}`,
                        defaultMessage: reason,
                      })}
                    >
                      <span
                        style={{
                          borderBottom: `1px dashed ${token.colorBorder}`,
                          cursor: 'help',
                        }}
                      >
                        {intl.formatMessage({
                          id: `issueReason_${reason}`,
                          defaultMessage: reason,
                        })}
                      </span>
                    </Tooltip>
                  ),
                },
                {
                  title: <FormattedMessage id="message" />,
                  dataIndex: 'message',
                  ellipsis: { showTitle: false },
                  render: (msg?: string) => <EllipsisCell text={msg} />,
                },
              ]}
            />
          </Card>
        )}

        <Card
          size="small"
          title={<FormattedMessage id="componentVersions" />}
          extra={
            <a
              href={`${docs}/upgrade-csi-driver`}
              target="_blank"
              rel="noreferrer"
            >
              <FormattedMessage id="upgradeGuide" />
            </a>
          }
        >
          <Table
            size="small"
            rowKey="name"
            pagination={false}
            dataSource={componentRows}
            scroll={{ x: 720 }}
            columns={[
              {
                title: <FormattedMessage id="component" />,
                dataIndex: 'name',
                render: (name: ComponentStatus['name'], r) => (
                  <Space direction="vertical" size={0}>
                    <Text strong>{componentLabel[name]}</Text>
                    {r.namespace && (
                      <Text type="secondary" style={{ fontSize: 12 }}>
                        {r.namespace}
                      </Text>
                    )}
                  </Space>
                ),
              },
              {
                title: <FormattedMessage id="readyPods" />,
                key: 'ready',
                render: (_, r) =>
                  r.installed ? (
                    <StatusTag state={r.ready === r.total ? 'ok' : 'critical'}>
                      {r.ready} / {r.total}
                    </StatusTag>
                  ) : (
                    '-'
                  ),
              },
              {
                title: <FormattedMessage id="runningVersion" />,
                key: 'versions',
                render: (_, r) =>
                  r.installed ? (
                    <Space size={4} wrap>
                      {r.images.map((img: ImageCount) => (
                        <Tooltip key={img.image} title={img.image}>
                          <Tag style={{ fontFamily: 'monospace' }}>
                            {img.version}
                            {(r.images.length > 1 || r.name === 'mountpod') &&
                              ` ×${img.count}`}
                          </Tag>
                        </Tooltip>
                      ))}
                    </Space>
                  ) : (
                    '-'
                  ),
              },
              {
                title: <FormattedMessage id="latestVersion" />,
                key: 'latest',
                render: (_, r) =>
                  r.release ? (
                    <ReleaseLink
                      release={r.release.data}
                      loading={r.release.isLoading}
                    />
                  ) : (
                    <Text type="secondary">-</Text>
                  ),
              },
            ]}
          />
        </Card>

        <Card
          size="small"
          title={<FormattedMessage id="recentWarningEvents" />}
        >
          <Table<OverviewEvent>
            size="small"
            rowKey={(r) => `${r.kind}/${r.name}/${r.reason}/${r.lastSeen}`}
            dataSource={data.events}
            scroll={{ x: 760 }}
            pagination={false}
            locale={{
              emptyText: (
                <Empty
                  image={Empty.PRESENTED_IMAGE_SIMPLE}
                  description={<FormattedMessage id="noRecentWarnings" />}
                />
              ),
            }}
            columns={[
              {
                title: <FormattedMessage id="lastSeen" />,
                dataIndex: 'lastSeen',
                width: 130,
                render: (t: string) => (
                  <Tooltip title={new Date(t).toLocaleString()}>
                    {relative(intl, t)}
                  </Tooltip>
                ),
              },
              {
                title: <FormattedMessage id="object" />,
                key: 'object',
                render: (_, r) => (
                  <ObjectRef kind={r.kind} ns={r.namespace} name={r.name} />
                ),
              },
              {
                title: <FormattedMessage id="reason" />,
                dataIndex: 'reason',
                width: 160,
              },
              {
                title: <FormattedMessage id="message" />,
                dataIndex: 'message',
                ellipsis: { showTitle: false },
                render: (msg?: string) => <EllipsisCell text={msg} />,
              },
              {
                title: '#',
                dataIndex: 'count',
                width: 60,
                align: 'right',
              },
            ]}
          />
        </Card>
      </Space>
    </PageContainer>
  )
}

export default Overview
