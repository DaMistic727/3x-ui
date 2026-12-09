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
  it('previews and applies a single-client migration URL and invalidates stale preview on edit', async () => {
    const previewRes: ClientMigrationPreviewResponse = {
      mode: 'template',
      scope: 'selected',
      totalTargeted: 1,
      readyCount: 1,
      clearCount: 0,
      unchangedCount: 0,
      unmatchedCount: 0,
      invalidCount: 0,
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
        },
      ],
      totalItems: 1,
      truncated: false,
    };
    const applyRes: ClientMigrationApplyResponse = {
      mode: 'template',
      updated: 1,
      cleared: 0,
      unchanged: 0,
      unmatchedCount: 0,
    };
    const onPreview = vi.fn().mockResolvedValue(okMsg(previewRes));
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

    await waitFor(() => expect(onPreview).toHaveBeenCalledTimes(1));
    expect(onPreview).toHaveBeenCalledWith({
      mode: 'template',
      scope: 'selected',
      emails: ['alice@example.com'],
      url: 'https://remna.example.com/api/sub/rw-1',
    });
    expect(await screen.findByText('https://remna.example.com/api/sub/rw-1')).toBeTruthy();
    expect(applyBtn.disabled).toBe(false);

    // Editing input clears stale preview so the operator cannot apply unpreviewed changes.
    fireEvent.change(urlInput, {
      target: { value: 'https://remna.example.com/api/sub/rw-2' },
    });
    expect(applyBtn.disabled).toBe(true);

    fireEvent.click(screen.getByRole('button', { name: /Preview/i }));
    await waitFor(() => expect(applyBtn.disabled).toBe(false));

    fireEvent.click(applyBtn);
    await waitFor(() => expect(onApply).toHaveBeenCalledTimes(1));
    expect(onApplied).toHaveBeenCalledWith(applyRes);
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it('supports bulk CSV/JSON mapping import and keeps apply disabled on invalid rows', async () => {
    const invalidPreview: ClientMigrationPreviewResponse = {
      mode: 'mapping',
      scope: '',
      totalTargeted: 1,
      readyCount: 0,
      clearCount: 0,
      unchangedCount: 0,
      unmatchedCount: 1,
      invalidCount: 1,
      canApply: false,
      warnings: ['happ_autodetect_disabled'],
      globalNewUrl: '',
      globalNewDomain: '',
      items: [
        {
          email: 'alice@example.com',
          subId: 'sub-alice',
          currentUrl: '',
          targetUrl: 'javascript:alert(1)',
          resolvedUrl: '',
          status: 'invalid',
          reason: 'must use http:// or https:// scheme',
        },
      ],
      totalItems: 1,
      truncated: false,
    };
    const onPreview = vi.fn().mockResolvedValue(okMsg(invalidPreview));
    const onApply = vi.fn();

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

    fireEvent.click(screen.getByText('CSV / JSON Import'));
    const textarea = screen.getByLabelText('Sub ID to New URL Mapping');
    fireEvent.change(textarea, {
      target: { value: 'subId,url\nsub-alice,javascript:alert(1)' },
    });

    fireEvent.click(screen.getByRole('button', { name: /Preview/i }));
    await waitFor(() => expect(onPreview).toHaveBeenCalledTimes(1));
    expect(onPreview).toHaveBeenCalledWith({
      mode: 'mapping',
      importFormat: 'auto',
      importData: 'subId,url\nsub-alice,javascript:alert(1)',
    });

    expect(
      await screen.findByText(/Happ Auto-Detect is disabled in Subscription Settings/i),
    ).toBeTruthy();
    const applyBtn = screen.getByRole('button', {
      name: /Apply Migration/i,
    }) as HTMLButtonElement;
    expect(applyBtn.disabled).toBe(true);
    expect(onApply).not.toHaveBeenCalled();
  });

  it('previews and confirms clearing migration URLs for all clients', async () => {
    const clearPreview: ClientMigrationPreviewResponse = {
      mode: 'clear',
      scope: 'all',
      totalTargeted: 2,
      readyCount: 0,
      clearCount: 2,
      unchangedCount: 0,
      unmatchedCount: 0,
      invalidCount: 0,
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
    fireEvent.click(screen.getByRole('button', { name: /Preview/i }));
    await waitFor(() =>
      expect(onPreview).toHaveBeenCalledWith({
        mode: 'clear',
        scope: 'all',
        emails: undefined,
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
        emails: undefined,
      }),
    );
  });
});
