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

import React, { useEffect, useMemo, useState } from 'react'
import { AutoComplete, Spin } from 'antd'
import { FormattedMessage } from 'react-intl'

import { useMountImageTags } from '@/hooks/cm-api.ts'

const defaultRepo = 'juicedata/mount'

function parseImageQuery(rawValue: string): {
  repoPrefix: string
  tagQuery: string
  shouldSearch: boolean
} {
  const raw = rawValue.trim()
  if (!raw) {
    return { repoPrefix: defaultRepo, tagQuery: '', shouldSearch: true }
  }

  const lastColon = raw.lastIndexOf(':')
  const lastSlash = raw.lastIndexOf('/')
  if (lastColon > lastSlash) {
    const repoPart = raw.slice(0, lastColon)
    const tagPart = raw.slice(lastColon + 1)
    if (repoPart === defaultRepo || repoPart.endsWith(`/${defaultRepo}`)) {
      return { repoPrefix: repoPart, tagQuery: tagPart, shouldSearch: true }
    }
    return { repoPrefix: repoPart, tagQuery: '', shouldSearch: false }
  }

  if (defaultRepo.includes(raw.toLowerCase())) {
    return { repoPrefix: defaultRepo, tagQuery: '', shouldSearch: true }
  }
  if (!raw.includes('/')) {
    return { repoPrefix: defaultRepo, tagQuery: raw, shouldSearch: true }
  }
  if (raw.endsWith(`/${defaultRepo}`)) {
    return { repoPrefix: raw, tagQuery: '', shouldSearch: true }
  }
  return { repoPrefix: raw, tagQuery: '', shouldSearch: false }
}

function formatDate(iso?: string): string {
  if (!iso) return ''
  const idx = iso.indexOf('T')
  return idx > 0 ? iso.slice(0, idx) : iso
}

const MountImageInput: React.FC<{
  edition: 'ce' | 'ee'
  value?: string
  onChange?: (value: string) => void
  placeholder?: string
}> = ({ edition, value, onChange, placeholder }) => {
  const [open, setOpen] = useState(false)
  const [userTyped, setUserTyped] = useState(false)

  const parsed = useMemo(() => {
    const res = parseImageQuery(value || '')
    if (!userTyped) {
      return { ...res, tagQuery: '' }
    }
    return res
  }, [userTyped, value])
  const [debouncedQuery, setDebouncedQuery] = useState('')

  useEffect(() => {
    const timer = window.setTimeout(() => {
      setDebouncedQuery(parsed.tagQuery)
    }, 250)
    return () => window.clearTimeout(timer)
  }, [parsed.tagQuery])

  const shouldFetch = open && parsed.shouldSearch
  const { data, isLoading, isValidating } = useMountImageTags(
    edition,
    debouncedQuery,
    shouldFetch,
  )

  const tags = data?.tags
  const options = useMemo(() => {
    if (!parsed.shouldSearch || !tags?.length) {
      return []
    }
    return tags.map((tag) => {
      const fullImage = `${parsed.repoPrefix}:${tag.name}`
      const dateStr = formatDate(tag.lastUpdated)
      return {
        value: fullImage,
        label: (
          <div className="config-autocomplete-option">
            <span className="config-autocomplete-main">{fullImage}</span>
            {dateStr && (
              <span className="config-autocomplete-sub">{dateStr}</span>
            )}
          </div>
        ),
      }
    })
  }, [tags, parsed.repoPrefix, parsed.shouldSearch])

  const unavailable = data?.unavailable
  const notFoundContent = useMemo(() => {
    if (!parsed.shouldSearch) {
      return null
    }
    if (isLoading || (isValidating && options.length === 0)) {
      return (
        <div className="config-autocomplete-empty">
          <Spin size="small" />
        </div>
      )
    }
    if (unavailable) {
      return (
        <div className="config-autocomplete-empty">
          <FormattedMessage id="dockerHubUnavailable" />
        </div>
      )
    }
    return (
      <div className="config-autocomplete-empty">
        <FormattedMessage id="noMatchingImages" />
      </div>
    )
  }, [unavailable, isLoading, isValidating, options.length, parsed.shouldSearch])

  return (
    <AutoComplete
      value={value}
      options={options}
      allowClear
      placeholder={placeholder}
      notFoundContent={notFoundContent}
      filterOption={false}
      onOpenChange={(nextOpen) => {
        setOpen(nextOpen)
        if (!nextOpen) {
          setUserTyped(false)
        }
      }}
      onChange={(nextValue) => {
        setUserTyped(true)
        onChange?.(nextValue)
      }}
      onSelect={(selected) => {
        setUserTyped(false)
        onChange?.(selected)
      }}
    />
  )
}

export default MountImageInput
