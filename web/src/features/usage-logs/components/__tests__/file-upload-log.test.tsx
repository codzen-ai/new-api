/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import {
  flexRender,
  getCoreRowModel,
  useReactTable,
} from '@tanstack/react-table'
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en.json'
import zh from '@/i18n/locales/zh.json'
import { api } from '@/lib/api'

import type { UsageLog } from '../../data/schema'
import type { LogOtherData } from '../../types'
import { useCommonLogsColumns } from '../columns/common-logs-columns'
import { CommonLogsFilterBar } from '../common-logs-filter-bar'
import { UsageLogsProvider } from '../usage-logs-provider'

vi.mock('@lobehub/icons', () => ({}))

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

function FilterFixture() {
  const table = useReactTable({
    data: [],
    columns: [],
    getCoreRowModel: getCoreRowModel(),
  })
  return (
    <UsageLogsProvider>
      <CommonLogsFilterBar table={table} />
    </UsageLogsProvider>
  )
}

it('offers File upload in the log type filter and searches type 100', async () => {
  vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: {
      success: true,
      data: url === '/api/user/self/groups' ? {} : { quota: 0, rpm: 0, tpm: 0 },
    },
  }))
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const logs = createRoute({
    getParentRoute: () => auth,
    path: '/usage-logs/$section',
    component: FilterFixture,
    validateSearch: (search: Record<string, unknown>) => search,
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([logs])]),
    history: createMemoryHistory({ initialEntries: ['/usage-logs/common'] }),
  })
  render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <RouterProvider router={router} />
    </QueryClientProvider>
  )

  await userEvent.click(await screen.findByRole('combobox', { name: 'Type' }))
  const option = screen.getByRole('option', { name: 'File upload' })
  expect(within(option).queryByText('Deprecated')).not.toBeInTheDocument()
  await userEvent.click(option)
  await userEvent.click(screen.getByRole('button', { name: 'Search' }))

  await waitFor(() =>
    expect(router.state.location.search).toMatchObject({
      type: ['100'],
      page: 1,
    })
  )
})

function uploadLog(other: LogOtherData): UsageLog {
  return {
    id: 1,
    user_id: 1,
    created_at: 1,
    type: 100,
    content: '',
    username: 'user',
    token_name: 'token',
    model_name: '',
    quota: 0,
    prompt_tokens: 0,
    completion_tokens: 0,
    use_time: 0,
    is_stream: false,
    channel: 0,
    channel_name: '',
    token_id: 1,
    group: '',
    ip: '',
    other: JSON.stringify(other),
    request_id: 'req-1',
    upstream_request_id: '',
  }
}

function DetailsCell(props: { log: UsageLog }) {
  const table = useReactTable({
    data: [props.log],
    columns: useCommonLogsColumns(false, false),
    getCoreRowModel: getCoreRowModel(),
  })
  const cell = table
    .getRowModel()
    .rows[0].getAllCells()
    .find((item) => item.column.id === 'content')
  if (!cell) throw new Error('The log must have a content column')
  return flexRender(cell.column.columnDef.cell, cell.getContext())
}

async function renderDetails(other: LogOtherData, lng = 'en') {
  const i18n = createInstance()
  await i18n.init({
    lng,
    resources: { en, zh },
    interpolation: { escapeValue: false },
  })
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={new QueryClient()}>
        <DetailsCell log={uploadLog(other)} />
      </QueryClientProvider>
    </I18nextProvider>
  )
}

it('shows the file name, size, gs:// URI and result of a successful upload', async () => {
  await renderDetails({
    content_parts: [{ key: 'File uploaded' }],
    file_upload: {
      size_bytes: 1_500_000,
      succeeded: true,
      upstream_status: 200,
      display_name: 'clip.mp4',
      uri: 'gs://fusion-public/abc',
    },
  })

  await userEvent.click(screen.getByRole('button', { name: /^clip\.mp4/ }))

  const dialog = await screen.findByRole('dialog')
  expect(within(dialog).getByText('clip.mp4')).toBeVisible()
  expect(within(dialog).getByText('1.5 MB')).toBeVisible()
  expect(within(dialog).getByText('gs://fusion-public/abc')).toBeVisible()
  expect(within(dialog).getByText('File uploaded')).toBeVisible()
})

it('leads a failed upload with its upstream status', async () => {
  await renderDetails({
    content_parts: [
      {
        key: 'File upload failed with upstream status {{status}}',
        params: { status: 400 },
      },
    ],
    file_upload: { size_bytes: 2048, succeeded: false, upstream_status: 400 },
  })

  expect(
    screen.getByRole('button', {
      name: /^File upload failed with upstream status 400/,
    })
  ).toBeVisible()
})

it('shows an upload the file service never answered as failed, in the viewer language', async () => {
  await renderDetails(
    {
      content_parts: [
        { key: 'File upload failed: the file storage service did not reply' },
      ],
      file_upload: { size_bytes: 2048, succeeded: false },
    },
    'zh'
  )

  const result = screen.getByText('文件上传失败：文件存储服务没有响应')
  expect(result).toBeVisible()
  expect(result).toHaveClass('text-red-600')
})
