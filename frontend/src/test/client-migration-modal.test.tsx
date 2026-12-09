import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';

import ClientMigrationModal from '@/pages/clients/ClientMigrationModal';
import type {
  ClientMigrationApplyResponse,
  ClientMigrationPreviewResponse,
} from '@/schemas/client';
import type { Msg } from '@/utils';

function okMsg<T>(obj: T): Msg<T> {
  return { success: true, msg: '', obj };
}

describe('ClientMigrationModal', () => {
  it('previews and applies a single-client migration URL with previewToken and ignores stale async preview races', async () => {
    const previewRes1: ClientMigrationPreviewResponse = {
      mode: 'template',
      scope: 'selected',
      previewToken: 'tok-1',
      totalTargeted: 1,
      readyCount: 1,
      clearCount: 0,
      unchangedCount: 0,
      unmatchedCount: 0,
      invalidCount: 0,
      duplicateUrlCount: 0,
      duplicateUrls: [],
      canApply: true,
      warnings: ['overrides_global_migration'],
      globalNewUrl: '',
      globalNewDomain: 'global.example.com',
      items: [
        {
          email: 'alice@example.com',
          subId: 'sub-alice',
          currentUrl: '',
          targetUrl: 'https://remna.example.com/api/sub/rw-1',
          resolvedUrl: 'https://remna.example.com/api/sub/rw-1',
          status: 'ready',
          reason: '',
          duplicateUrl: false,
          sharedSubId: false,
        },
      ],
      totalItems: 1,
      truncated: false,
    };
    const previewRes2: ClientMigrationPreviewResponse = {
      ...previewRes1,
      previewToken: 'tok-2',
      items: [
        {
          ...previewRes1.items[0]!,
          targetUrl: 'https://remna.example.com/api/sub/rw-2',
          resolvedUrl: 'https://remna.example.com/api/sub/rw-2',
        },
      ],
    };
    const applyRes: ClientMigrationApplyResponse = {
      mode: 'template',
      updated: 1,
      cleared: 0,
      unchanged: 0,
      unmatchedCount: 0,
    };

    let resolveSlowPreview!: (v: Msg<ClientMigrationPreviewResponse>) => void;
    const slowPreviewPromise = new Promise<Msg<ClientMigrationPreviewResponse>>((resolve) => {
      resolveSlowPreview = resolve;
    });

    const onPreview = vi
      .fn()
      .mockReturnValueOnce(slowPreviewPromise)
      .mockResolvedValueOnce(okMsg(previewRes2));
    const onApply = vi.fn().mockResolvedValue(okMsg(applyRes));
    const onApplied = vi.fn();
    const onOpenChange = vi.fn();

    render(
      <ClientMigrationModal
        open
        singleClient={{ email: 'alice@example.com', subId: 'sub-alice', subMigrationUrl: '' }}
        selectedEmails={[]}
        totalClients={10}
        onOpenChange={onOpenChange}
        onPreview={onPreview}
        onApply={onApply}
        onApplied={onApplied}
      />,
    );

    const applyBtn = screen.getByRole('button', {
      name: /Apply Migration/i,
    }) as HTMLButtonElement;
    expect(applyBtn.disabled).toBe(true);

    const urlInput = screen.getByLabelText('New Subscription URL (New-Url)');
    fireEvent.change(urlInput, {
      target: { value: 'https://remna.example.com/api/sub/rw-1' },
    });
    fireEvent.click(screen.getByRole('button', { name: /Preview/i }));

    // Edit input while the first preview is still in flight; when the slow preview resolves,
    // it must be ignored so stale preview data never enables Apply.
    fireEvent.change(urlInput, {
      target: { value: 'https://remna.example.com/api/sub/rw-2' },
    });
    resolveSlowPreview(okMsg(previewRes1));
    await Promise.resolve();
    expect(applyBtn.disabled).toBe(true);
    expect(screen.queryByText('https://remna.example.com/api/sub/rw-1')).toBeNull();

    // Run fresh preview for rw-2 and confirm Apply passes the exact previewToken.
    fireEvent.click(screen.getByRole('button', { name: /Preview/i }));
    expect(await screen.findByText('https://remna.example.com/api/sub/rw-2')).toBeTruthy();
    await waitFor(() => expect(applyBtn.disabled).toBe(false));

    fireEvent.click(applyBtn);
    await waitFor(() => expect(onApply).toHaveBeenCalledTimes(1));
    expect(onApply).toHaveBeenCalledWith({
      mode: 'template',
      scope: 'selected',
      emails: ['alice@example.com'],
      url: 'https://remna.example.com/api/sub/rw-2',
      previewToken: 'tok-2',
    });
    expect(onApplied).toHaveBeenCalledWith(applyRes);
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it('blocks duplicate resolved URLs until operator opts in and re-runs preview', async () => {
    const blockedPreview: ClientMigrationPreviewResponse = {
      mode: 'template',
      scope: 'selected',
      previewToken: '',
      totalTargeted: 2,
      readyCount: 2,
      clearCount: 0,
      unchangedCount: 0,
      unmatchedCount: 0,
      invalidCount: 0,
      duplicateUrlCount: 2,
      duplicateUrls: ['https://remna.example.com/same'],
      canApply: false,
      warnings: ['duplicate_resolved_urls'],
      globalNewUrl: '',
      globalNewDomain: '',
      items: [
        {
          email: 'alice@example.com',
          subId: 'sub-alice',
          currentUrl: '',
          targetUrl: 'https://remna.example.com/same',
          resolvedUrl: 'https://remna.example.com/same',
          status: 'ready',
          reason: '',
          duplicateUrl: true,
          sharedSubId: false,
        },
        {
          email: 'bob@example.com',
          subId: 'sub-bob',
          currentUrl: '',
          targetUrl: 'https://remna.example.com/same',
          resolvedUrl: 'https://remna.example.com/same',
          status: 'ready',
          reason: '',
          duplicateUrl: true,
          sharedSubId: false,
        },
      ],
      totalItems: 2,
      truncated: false,
    };
    const allowedPreview: ClientMigrationPreviewResponse = {
      ...blockedPreview,
      previewToken: 'tok-dup-ok',
      canApply: true,
    };
    const onPreview = vi
      .fn()
      .mockResolvedValueOnce(okMsg(blockedPreview))
      .mockResolvedValueOnce(okMsg(allowedPreview));
    const onApply = vi.fn().mockResolvedValue(
      okMsg<ClientMigrationApplyResponse>({
        mode: 'template',
        updated: 2,
        cleared: 0,
        unchanged: 0,
        unmatchedCount: 0,
      }),
    );

    render(
      <ClientMigrationModal
        open
        selectedEmails={['alice@example.com', 'bob@example.com']}
        totalClients={20}
        onOpenChange={vi.fn()}
        onPreview={onPreview}
        onApply={onApply}
      />,
    );

    const urlInput = screen.getByLabelText('New Subscription URL (New-Url)');
    fireEvent.change(urlInput, { target: { value: 'https://remna.example.com/same' } });
    fireEvent.click(screen.getByRole('button', { name: /Preview/i }));

    expect(
      await screen.findByText(/resolve to a New-Url shared by different subscribers/i),
    ).toBeTruthy();
    const applyBtn = screen.getByRole('button', { name: /Apply Migration/i }) as HTMLButtonElement;
    expect(applyBtn.disabled).toBe(true);

    // Checking opt-in clears preview and requires a fresh Preview before Apply.
    fireEvent.click(screen.getByRole('checkbox'));
    expect(applyBtn.disabled).toBe(true);

    fireEvent.click(screen.getByRole('button', { name: /Preview/i }));
    await waitFor(() => expect(onPreview).toHaveBeenCalledTimes(2));
    expect(onPreview).toHaveBeenLastCalledWith({
      mode: 'template',
      scope: 'selected',
      emails: ['alice@example.com', 'bob@example.com'],
      url: 'https://remna.example.com/same',
      allowDuplicateUrls: true,
    });
    await waitFor(() => expect(applyBtn.disabled).toBe(false));

    fireEvent.click(applyBtn);
    await waitFor(() =>
      expect(onApply).toHaveBeenCalledWith({
        mode: 'template',
        scope: 'selected',
        emails: ['alice@example.com', 'bob@example.com'],
        url: 'https://remna.example.com/same',
        allowDuplicateUrls: true,
        previewToken: 'tok-dup-ok',
      }),
    );
  });

  it('requires explicit scope selection for all clients instead of defaulting implicitly to all', async () => {
    const clearPreview: ClientMigrationPreviewResponse = {
      mode: 'clear',
      scope: 'all',
      previewToken: 'tok-clear-all',
      totalTargeted: 2,
      readyCount: 0,
      clearCount: 2,
      unchangedCount: 0,
      unmatchedCount: 0,
      invalidCount: 0,
      duplicateUrlCount: 0,
      duplicateUrls: [],
      canApply: true,
      warnings: ['falls_back_to_global_migration'],
      globalNewUrl: 'https://global.example.com/sub/{{SUB_ID}}',
      globalNewDomain: '',
      items: [
        {
          email: 'alice@example.com',
          subId: 'sub-alice',
          currentUrl: 'https://remna.example.com/a',
          targetUrl: '',
          resolvedUrl: '',
          status: 'clear',
          reason: '',
          duplicateUrl: false,
          sharedSubId: false,
        },
      ],
      totalItems: 1,
      truncated: false,
    };
    const clearApply: ClientMigrationApplyResponse = {
      mode: 'clear',
      updated: 0,
      cleared: 2,
      unchanged: 0,
      unmatchedCount: 0,
    };
    const onPreview = vi.fn().mockResolvedValue(okMsg(clearPreview));
    const onApply = vi.fn().mockResolvedValue(okMsg(clearApply));

    render(
      <ClientMigrationModal
        open
        selectedEmails={[]}
        totalClients={2}
        onOpenChange={vi.fn()}
        onPreview={onPreview}
        onApply={onApply}
      />,
    );

    fireEvent.click(screen.getByText('Clear Migration'));
    const previewBtn = screen.getByRole('button', { name: /Preview/i }) as HTMLButtonElement;
    // Scope is unset when no clients are selected, so Preview stays disabled until All is chosen.
    expect(previewBtn.disabled).toBe(true);

    fireEvent.click(screen.getByLabelText(/All clients/i));
    expect(previewBtn.disabled).toBe(false);
    fireEvent.click(previewBtn);

    await waitFor(() =>
      expect(onPreview).toHaveBeenCalledWith({
        mode: 'clear',
        scope: 'all',
      }),
    );

    const clearBtn = screen.getByRole('button', {
      name: /Clear Migration/i,
    }) as HTMLButtonElement;
    await waitFor(() => expect(clearBtn.disabled).toBe(false));
    fireEvent.click(clearBtn);

    await waitFor(() =>
      expect(onApply).toHaveBeenCalledWith({
        mode: 'clear',
        scope: 'all',
        previewToken: 'tok-clear-all',
      }),
    );
  });
});
