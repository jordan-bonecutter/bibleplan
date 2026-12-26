import { render, screen, fireEvent } from '@testing-library/react';
import App from './App';

test('shows the plan and previews the reading for the start date', async () => {
  global.fetch = jest.fn(() => Promise.resolve({
    ok: true,
    json: () => Promise.resolve(['Genesis 9,10', 'Matthew 9', 'Ezra 9', 'Acts 9']),
  }));

  render(<App />);

  expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent(/Bible Reading Plan/);
  expect(screen.getByRole('button', { name: /send me the readings/i })).toBeInTheDocument();
  expect(await screen.findByText('Genesis 9, 10')).toBeInTheDocument();
  expect(screen.getByText('Acts 9')).toBeInTheDocument();
});

test('confirms a sign-up from the emailed link', async () => {
  window.history.pushState({}, '', '/?confirm=abc123');
  global.fetch = jest.fn(() => Promise.resolve({
    status: 200,
    json: () => Promise.resolve({ email: 'reader@example.com', startDay: '2020-01-01T00:00:00Z' }),
  }));

  render(<App />);
  expect(global.fetch).not.toHaveBeenCalled();

  fireEvent.click(screen.getByRole('button', { name: /confirm my plan/i }));

  expect(await screen.findByRole('heading', { level: 1, name: 'You’re signed up' })).toBeInTheDocument();
  expect(screen.getByText('reader@example.com')).toBeInTheDocument();
  expect(global.fetch).toHaveBeenCalledWith(
    expect.stringMatching(/\/plan\/confirm$/),
    expect.objectContaining({ method: 'POST', body: JSON.stringify({ token: 'abc123' }) }),
  );
  window.history.pushState({}, '', '/');
});
