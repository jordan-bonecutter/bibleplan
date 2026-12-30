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

test('sends the bot checks along with a sign-up', async () => {
  global.fetch = jest.fn((url, options = {}) => Promise.resolve({
    ok: true,
    status: 200,
    json: () => Promise.resolve(String(url).endsWith('/captcha') ? { token: 'tok', image: 'data:image/png;base64,AAAA' } : []),
    text: () => Promise.resolve(''),
  }));

  render(<App />);
  expect(await screen.findByAltText(/numbers to type/i)).toBeInTheDocument();
  fireEvent.change(screen.getByPlaceholderText('you@example.com'), { target: { value: 'reader@example.com' } });
  fireEvent.change(screen.getByPlaceholderText('12345'), { target: { value: '40219' } });
  fireEvent.click(screen.getByRole('button', { name: /send me the readings/i }));

  expect(await screen.findByText(/We sent a link to reader@example.com/)).toBeInTheDocument();
  const put = global.fetch.mock.calls.find(([, options]) => options && options.method === 'PUT');
  const body = JSON.parse(put[1].body);
  expect(body.email).toBe('reader@example.com');
  expect(body.website).toBe('');
  expect(typeof body.elapsed).toBe('number');
  expect(body.captcha).toBe('tok');
  expect(body.code).toBe('40219');
  // The code is single-use, so another is fetched for the next attempt.
  expect(global.fetch.mock.calls.filter(([url]) => String(url).endsWith('/captcha'))).toHaveLength(2);
});
