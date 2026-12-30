export class MarmotError extends Error {
  statusCode: number | undefined;
  /**
   * The server's name for this error, such as `not_eligible`. It never changes, while the message is for people and
   * may. Undefined when the server gave none.
   */
  code: string | undefined;

  constructor(message: string, statusCode?: number, code?: string) {
    super(message);
    this.name = "MarmotError";
    this.statusCode = statusCode;
    this.code = code;
  }
}

export class AuthError extends MarmotError {
  constructor(message: string, statusCode?: number, code?: string) {
    super(message, statusCode, code);
    this.name = "AuthError";
  }
}

export class NotFoundError extends MarmotError {
  constructor(message: string, statusCode?: number, code?: string) {
    super(message, statusCode, code);
    this.name = "NotFoundError";
  }
}

export class ValidationError extends MarmotError {
  constructor(message: string, statusCode?: number, code?: string) {
    super(message, statusCode, code);
    this.name = "ValidationError";
  }
}

export class RateLimitError extends MarmotError {
  constructor(message: string, statusCode?: number, code?: string) {
    super(message, statusCode, code);
    this.name = "RateLimitError";
  }
}

export class ServerError extends MarmotError {
  constructor(message: string, statusCode?: number, code?: string) {
    super(message, statusCode, code);
    this.name = "ServerError";
  }
}

export function isNotFound(err: unknown): err is NotFoundError {
  return err instanceof NotFoundError;
}

export function isRateLimit(err: unknown): err is RateLimitError {
  return err instanceof RateLimitError;
}
