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

import useSWR from 'swr'

import { VersionInfo } from '@/hooks/use-version.ts'

// Mirrors pkg/dashboard/overview.go
export type ImageCount = { image: string; version: string; count: number }

export type ComponentName =
  | 'controller'
  | 'node'
  | 'dashboard'
  | 'operator'
  | 'mountpod'

export type ComponentStatus = {
  name: ComponentName
  namespace?: string
  installed: boolean
  total: number
  ready: number
  images: ImageCount[]
}

export type PhaseSummary = { total: number; byPhase: Record<string, number> }

export type CRSummary = PhaseSummary & { installed: boolean }

export type MountPodSummary = {
  total: number
  running: number
  pending: number
  notReady: number
  failed: number
  terminating: number
  restarted: number
  nodes: number
}

export type AppPodSummary = {
  total: number
  ready: number
  pending: number
  notReady: number
  sidecar: number
  mountStuck: number
}

export type IssueLevel = 'critical' | 'warning'

export type OverviewIssue = {
  level: IssueLevel
  kind: string
  namespace?: string
  name: string
  reason: string
  message?: string
}

export type OverviewEvent = {
  namespace: string
  kind: string
  name: string
  reason: string
  message: string
  count: number
  lastSeen: string
}

export type Overview = {
  dashboardVersion: VersionInfo
  sysNamespace: string
  components: ComponentStatus[]
  nodes: { total: number; ready: number; withCSI: number; withMounts: number }
  pvs: PhaseSummary
  pvcs: PhaseSummary
  storageClasses: number
  mountPods: MountPodSummary
  appPods: AppPodSummary
  cacheGroups: CRSummary
  warmUps: CRSummary
  syncs: CRSummary
  issues: OverviewIssue[]
  issueTotal: number
  events: OverviewEvent[]
  errors?: string[]
}

export function useOverview() {
  return useSWR<Overview>('/api/v1/overview', { refreshInterval: 15000 })
}

export type Release = { tag: string; url: string; publishedAt: string }

export const releaseRepos = {
  csi: 'juicedata/juicefs-csi-driver',
  operator: 'juicedata/juicefs-operator',
} as const

const releaseTTL = 6 * 60 * 60 * 1000

// fetchLatestRelease asks GitHub from the browser, not from the cluster: the
// dashboard pod is often in an air-gapped network while the user's browser is
// not. Results are cached in localStorage to stay well within GitHub's
// unauthenticated rate limit.
async function fetchLatestRelease(repo: string): Promise<Release> {
  const cacheKey = `jfs-latest-release:${repo}`
  try {
    const cached = JSON.parse(localStorage.getItem(cacheKey) || 'null') as
      | (Release & { ts: number })
      | null
    if (cached && Date.now() - cached.ts < releaseTTL) return cached
  } catch {
    // storage unavailable; fall through to the network
  }
  const res = await fetch(`https://api.github.com/repos/${repo}/releases/latest`, {
    headers: { Accept: 'application/vnd.github+json' },
  })
  if (!res.ok) throw new Error(`GitHub API ${res.status}`)
  const body = (await res.json()) as {
    tag_name: string
    html_url: string
    published_at: string
  }
  const release = {
    tag: body.tag_name,
    url: body.html_url,
    publishedAt: body.published_at,
  }
  try {
    localStorage.setItem(cacheKey, JSON.stringify({ ...release, ts: Date.now() }))
  } catch {
    // ignore
  }
  return release
}

export function useLatestRelease(repo: string) {
  return useSWR<Release>(['latest-release', repo], () => fetchLatestRelease(repo), {
    revalidateOnFocus: false,
    shouldRetryOnError: false,
    dedupingInterval: releaseTTL,
    // offline / rate limited is expected; the page shows "unknown" instead
    onError: () => {},
  })
}
